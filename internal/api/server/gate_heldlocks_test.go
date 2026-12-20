package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// heldLockSince returns the time when the holder took the held lock of the
// tests.
func heldLockSince() time.Time {
	return time.UnixMilli(1_760_000_000_000).UTC()
}

// plannedGateDoc is a gate at change.planned: it meets no held lock.
const plannedGateDoc = `{"decisionPoint":"change.planned","condition":"context.plan.available && ` +
	`context.plan.destroy > 0","outcome":"deny","message":"No destroy","mode":"enforce"}`

// heldUnitLocks is a reader of the unit locks that holds one tool lock: alice
// holds the OpenTofu workspace held of acme. The workspace net of acme and the
// workspace held of beta hold no lock.
type heldUnitLocks struct{}

func (heldUnitLocks) ListUnits(_ context.Context, ns namespace.Name) ([]inventory.Entry, error) {
	held := inventory.Entry{
		LastChanged: heldLockSince(), Namespace: ns, Tool: "opentofu", Name: "held", UnitID: "ws-held-" + ns.String(),
		DisplayName: "held", Status: "", ResourceCount: nil, Lock: nil, LastRelease: nil, ManualLock: nil,
		Collection: "", Labels: map[string]string{},
	}
	free := held
	free.Name, free.UnitID = "net", "ws-gate-net"

	if ns == "acme" {
		held.Lock = &inventory.Lock{Since: heldLockSince(), Holder: "alice", Operation: "apply"}
	}

	return []inventory.Entry{held, free}, nil
}

// heldLockItem is one held lock of the 409 answer.
type heldLockItem struct {
	UnitID    string `json:"unitID"`
	Tool      string `json:"tool"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Holder    string `json:"holder"`
	Since     string `json:"since"`
}

// heldLockAnswer is the part of the 409 answer that the tests read.
type heldLockAnswer struct {
	ErrorCode string         `json:"errorCode"`
	HeldLocks []heldLockItem `json:"heldLocks"`
}

// failingUnitLocks is a reader of the unit locks that fails, as a store that
// is down does.
type failingUnitLocks struct{}

var errUnitLocksDown = errors.New("unit locks down")

func (failingUnitLocks) ListUnits(context.Context, namespace.Name) ([]inventory.Entry, error) {
	return nil, errUnitLocksDown
}

// TestGateSaveWithHeldLocks sends each save of a gate straight to the route,
// with a tool lock held on the workspace held of acme, and none on the
// workspace net. A save of a gate at
// state.write without acceptHeldLocks answers 409 with each held lock and
// stores nothing. With acceptHeldLocks, it stores the gate and the entry names
// the lock. A gate at another decision point, or a scope that holds no locked
// unit, needs no flag.
func TestGateSaveWithHeldLocks(t *testing.T) {
	t.Parallel()

	accepted := `{"decisionPoint":"state.write","condition":"context.operation.kind == \"write\"",` +
		`"outcome":"deny","message":"Writes are frozen","mode":"enforce","acceptHeldLocks":true}`

	cases := []struct {
		name   string
		target string
		body   string
		status int
		code   string
		named  bool
	}{
		{
			"a state.write gate of the namespace without the flag", "acme/gates/freeze", freezeGateDoc, 409,
			"gate.held-locks", false,
		},
		{
			"a state.write gate of the locked unit without the flag", "acme/units/by-name/opentofu/held/gates/freeze",
			freezeGateDoc, 409, "gate.held-locks", false,
		},
		{"a state.write gate of the namespace with the flag", "acme/gates/freeze", accepted, 200, "", true},
		{"a gate at change.planned needs no flag", "acme/gates/plan", plannedGateDoc, 200, "", false},
		{
			"a state.write gate of another unit needs no flag", "acme/units/by-name/opentofu/net/gates/freeze",
			freezeGateDoc, 200, "", false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newGateEnvLocks(t, adminGates(), false, nil, func(apiserver.UnitLocks) apiserver.UnitLocks {
				return heldUnitLocks{}
			})
			st := h.env.store

			rec := serveGate(t, h, gateCall{http.MethodPut, gateBase + tc.target, tc.body, ""})
			wantStatus(t, rec, tc.status)

			if tc.status == http.StatusConflict {
				checkHeldLockAnswer(t, rec.Body.Bytes())
				wantStatus(t, serveGate(t, h, gateCall{http.MethodGet, gateBase + tc.target, "", ""}),
					http.StatusNotFound)
			}

			if got := entryNamesHeldLock(t, st); got != tc.named {
				t.Fatalf("an entry names the held lock = %t, want %t", got, tc.named)
			}
		})
	}
}

// TestGateSaveFailsClosedWhenLocksCannotBeRead proves that a save of a gate
// at state.write answers 503 and stores nothing when the held locks cannot be
// read, also with acceptHeldLocks: the save never goes on without the read.
func TestGateSaveFailsClosedWhenLocksCannotBeRead(t *testing.T) {
	t.Parallel()

	accepted := strings.Replace(freezeGateDoc, `"mode":"enforce"`, `"mode":"enforce","acceptHeldLocks":true`, 1)

	for _, body := range []string{freezeGateDoc, accepted} {
		g := newGateEnvLocks(t, adminGates(), false, nil, func(apiserver.UnitLocks) apiserver.UnitLocks {
			return failingUnitLocks{}
		})
		item := gateBase + "acme/gates/freeze"

		rec := serveGate(t, g, gateCall{http.MethodPut, item, body, ""})
		wantStatus(t, rec, http.StatusServiceUnavailable)

		if !strings.Contains(rec.Body.String(), `"errorCode":"gate.unavailable"`) {
			t.Errorf("body = %s, want the code gate.unavailable", rec.Body.String())
		}

		if strings.Contains(rec.Body.String(), errUnitLocksDown.Error()) {
			t.Errorf("body = %s, want no text of the cause", rec.Body.String())
		}

		wantStatus(t, serveGate(t, g, gateCall{http.MethodGet, item, "", ""}), http.StatusNotFound)
	}
}

// checkHeldLockAnswer fails unless body is the 409 answer that names the
// held lock of the workspace held, with its holder and its time.
func checkHeldLockAnswer(t *testing.T, body []byte) {
	t.Helper()

	var got heldLockAnswer
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode the answer %s: %v", body, err)
	}

	if got.ErrorCode != "gate.held-locks" || len(got.HeldLocks) != 1 {
		t.Fatalf("answer = %s, want the code gate.held-locks and one held lock", body)
	}

	l := got.HeldLocks[0]
	if l.UnitID != "ws-held-acme" || l.Tool != "opentofu" || l.Namespace != "acme" || l.Name != "held" ||
		l.Holder != "alice" || l.Since != heldLockSince().Format(time.RFC3339) {
		t.Fatalf("held lock = %+v, want the lock of acme/held that alice holds", l)
	}
}

// entryNamesHeldLock reports whether an audit entry of acme names the held
// lock of the workspace held.
func entryNamesHeldLock(t *testing.T, st *sqlite.Store) bool {
	t.Helper()

	entries := listNamespaceEntries(t, st, "acme")
	for i := range entries {
		if entries[i].Outcome != audit.OutcomeSuccess {
			continue
		}

		for _, c := range entries[i].Changes {
			if strings.HasSuffix(c.Key, ".heldLocks") && strings.Contains(c.New, "opentofu:acme/held (ws-held-acme)") &&
				strings.Contains(c.New, "held by alice since "+heldLockSince().Format(time.RFC3339)) {
				return true
			}
		}
	}

	return false
}
