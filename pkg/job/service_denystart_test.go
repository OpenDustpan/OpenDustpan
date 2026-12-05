package job_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var (
	errListDown  = errors.New("freeze list is down")
	errDenyWrite = errors.New("denial write is down")
)

func refreshRequest(r *rig) job.StartRequest {
	req := r.plan("")
	req.Operation = job.OperationRefresh

	return req
}

// checkDenial checks that the store holds one denial entry for the refused
// start of ada, with the freeze ID in its reason.
func checkDenial(t *testing.T, r *rig, freeze string) {
	t.Helper()

	if len(r.store.denials) != 1 {
		t.Fatalf("denial entries = %d, want 1", len(r.store.denials))
	}

	e := r.store.denials[0]
	if e.Outcome != audit.OutcomeDenied || e.Subject != "ada" || e.Kind != audit.KindChange ||
		e.Object != r.unit.String() || e.RequestID != "req-1" {
		t.Fatalf("denial entry = %+v, want a denied change of ada on the unit", e)
	}

	if !strings.Contains(e.Reason, freeze) {
		t.Fatalf("denial reason = %q, want the freeze %s", e.Reason, freeze)
	}

	if err := e.Validate(); err != nil {
		t.Fatalf("denial entry does not validate: %v", err)
	}
}

// Layer: the service. The fake store has no freeze rule, so the gate of the
// service refuses the start, and the service writes the denial. Remove the
// DenyStart call of persist and this test fails.
func TestStartFrozenByTheGateWritesOneDenial(t *testing.T) {
	t.Parallel()

	r := freezeRig(t, svcFreezes{list: []job.Freeze{activeFreeze()}, err: nil}, allowApply)

	_, err := r.svc.Start(t.Context(), actorOf("ada"), refreshRequest(r))
	if !errors.Is(err, job.ErrFrozen) {
		t.Fatalf("Start = %v, want ErrFrozen", err)
	}

	if _, ok := errors.AsType[*job.DenialRecordedError](err); !ok {
		t.Fatalf("Start = %v, want a DenialRecordedError", err)
	}

	if len(r.store.creates) != 0 {
		t.Fatalf("Create calls = %d, want none", len(r.store.creates))
	}

	checkDenial(t, r, "frz-1")
}

// Layer: the service, for a store that refuses the dispatch in a freeze that
// the gate did not see.
func TestStartFrozenByTheStoreWritesOneDenial(t *testing.T) {
	t.Parallel()

	r := newRig(t, allowApply, storeFails(&job.FrozenError{Freeze: "frz-9"}))

	_, err := r.svc.Start(t.Context(), actorOf("ada"), refreshRequest(r))
	if !errors.Is(err, job.ErrFrozen) {
		t.Fatalf("Start = %v, want ErrFrozen", err)
	}

	if _, ok := errors.AsType[*job.DenialRecordedError](err); !ok {
		t.Fatalf("Start = %v, want a DenialRecordedError", err)
	}

	checkDenial(t, r, "frz-9")
}

// A store that returns a plain ErrFrozen has no freeze ID: the denial still
// exists.
func TestStartFrozenByTheStoreWithNoIDWritesOneDenial(t *testing.T) {
	t.Parallel()

	r := newRig(t, allowApply, storeFails(job.ErrFrozen))

	if _, err := r.svc.Start(t.Context(), actorOf("ada"), refreshRequest(r)); !errors.Is(err, job.ErrFrozen) {
		t.Fatalf("Start = %v, want ErrFrozen", err)
	}

	checkDenial(t, r, "freeze is active")
}

// Layer: the service, for a store that refuses the dispatch with a damaged
// freeze: the store read an active freeze that this version cannot read, as
// the SQL store does for a row with an empty ID. The refusal writes its
// denial entry like a frozen refusal. Remove the ErrFreezeDamaged case of
// recordFrozen and this test fails: the start stays refused, and no entry is
// written.
func TestStartFrozenDamagedByTheStoreWritesOneDenial(t *testing.T) {
	t.Parallel()

	r := newRig(t, allowApply, storeFails(job.ErrFreezeDamaged))

	_, err := r.svc.Start(t.Context(), actorOf("ada"), refreshRequest(r))
	if !errors.Is(err, job.ErrFreezeDamaged) {
		t.Fatalf("Start = %v, want ErrFreezeDamaged", err)
	}

	if _, ok := errors.AsType[*job.DenialRecordedError](err); !ok {
		t.Fatalf("Start = %v, want a DenialRecordedError", err)
	}

	checkDenial(t, r, "damaged")
}

// Fail closed: when the denial write fails, the start stays refused with
// ErrFrozen, and the error says that no denial entry exists.
func TestStartFrozenWhenTheDenialWriteFails(t *testing.T) {
	t.Parallel()

	r := freezeRig(t, svcFreezes{list: []job.Freeze{activeFreeze()}, err: nil}, allowApply,
		func(_ *job.ServiceConfig, r *rig) { r.store.denyErr = errDenyWrite })

	_, err := r.svc.Start(t.Context(), actorOf("ada"), refreshRequest(r))
	if !errors.Is(err, job.ErrFrozen) || !errors.Is(err, errDenyWrite) {
		t.Fatalf("Start = %v, want ErrFrozen and the write error", err)
	}

	if _, ok := errors.AsType[*job.DenialRecordedError](err); ok {
		t.Fatalf("Start = %v, want no DenialRecordedError", err)
	}

	if len(r.store.creates) != 0 {
		t.Fatalf("Create calls = %d, want none", len(r.store.creates))
	}
}

// storeWithNoDenier hides the DenyStart method of its store: it is a
// job.Store and no job.StartDenier.
type storeWithNoDenier struct {
	job.Store
}

// Fail closed: for a store that is no StartDenier, the start stays refused
// with ErrFrozen, and the error says that no denial entry exists.
func TestStartFrozenWhenTheStoreIsNoDenier(t *testing.T) {
	t.Parallel()

	r := freezeRig(t, svcFreezes{list: []job.Freeze{activeFreeze()}, err: nil}, allowApply,
		func(cfg *job.ServiceConfig, r *rig) { cfg.Store = storeWithNoDenier{Store: r.store} })

	_, err := r.svc.Start(t.Context(), actorOf("ada"), refreshRequest(r))
	if !errors.Is(err, job.ErrFrozen) {
		t.Fatalf("Start = %v, want ErrFrozen", err)
	}

	if _, ok := errors.AsType[*job.DenialRecordedError](err); ok {
		t.Fatalf("Start = %v, want no DenialRecordedError", err)
	}

	if len(r.store.creates) != 0 || len(r.store.denials) != 0 {
		t.Fatalf("Create calls = %d, denial entries = %d; want none", len(r.store.creates), len(r.store.denials))
	}
}

// Layer: the service. A break-glass start without the break-freeze action in
// an active freeze is an ErrFrozen refusal, so the service writes its denial
// entry, and the entry names the refused break-freeze action on the
// namespace. Remove the recordFrozen call of breakFreezeDenial and this test
// fails.
func TestBreakGlassWithoutBreakFreezeWritesOneDenial(t *testing.T) {
	t.Parallel()

	r := freezeRig(t, svcFreezes{list: []job.Freeze{activeFreeze()}, err: nil}, dropBreakFreeze)

	req := r.plan("")
	req.RequestID = "req-1"
	req.BreakGlass = &job.BreakGlass{Reason: "outage", Freeze: ""}

	_, err := r.svc.Start(t.Context(), actorOf("ada"), req)
	if !errors.Is(err, job.ErrFrozen) {
		t.Fatalf("Start = %v, want ErrFrozen", err)
	}

	if _, ok := errors.AsType[*job.DenialRecordedError](err); !ok {
		t.Fatalf("Start = %v, want a DenialRecordedError", err)
	}

	if len(r.store.creates) != 0 || len(r.store.denials) != 1 {
		t.Fatalf("Create calls = %d, denial entries = %d; want none and 1", len(r.store.creates),
			len(r.store.denials))
	}

	e := r.store.denials[0]
	acme := identity.NamespaceObject("acme")

	if e.Outcome != audit.OutcomeDenied || e.Subject != "ada" || e.Action != string(job.ActionNamespaceBreakFreeze) ||
		e.Object != acme.String() || e.RequestID != "req-1" || !strings.Contains(e.Reason, "frz-1") {
		t.Fatalf("denial entry = %+v, want ada's denied break-freeze on acme that names frz-1", e)
	}

	if err := e.Validate(); err != nil {
		t.Fatalf("denial entry does not validate: %v", err)
	}
}

// Fail closed: when the fence of the namespace cannot be read, the
// break-glass start stays refused with ErrFrozen, and the error says that no
// denial entry exists.
func TestBreakGlassWithoutBreakFreezeWhenTheFenceFails(t *testing.T) {
	t.Parallel()

	r := freezeRig(t, svcFreezes{list: []job.Freeze{activeFreeze()}, err: nil}, dropBreakFreeze,
		func(cfg *job.ServiceConfig, _ *rig) { cfg.Fences = svcFences{err: errDriver} })

	req := r.plan("")
	req.BreakGlass = &job.BreakGlass{Reason: "outage", Freeze: ""}

	_, err := r.svc.Start(t.Context(), actorOf("ada"), req)
	if !errors.Is(err, job.ErrFrozen) || !errors.Is(err, errDriver) {
		t.Fatalf("Start = %v, want ErrFrozen and the fence error", err)
	}

	if _, ok := errors.AsType[*job.DenialRecordedError](err); ok {
		t.Fatalf("Start = %v, want no DenialRecordedError", err)
	}

	if len(r.store.denials) != 0 {
		t.Fatalf("denial entries = %d, want none", len(r.store.denials))
	}
}

// Fail closed: a denial entry that does not validate is not written. The
// start stays refused with ErrFrozen, and the error is no
// DenialRecordedError. The refusal of a break-glass start without the
// break-freeze action comes before the service builds the entry of the start,
// so a user agent above the limit of an entry reaches the denial entry.
func TestStartFrozenWithAnInvalidEntryWritesNoDenial(t *testing.T) {
	t.Parallel()

	r := freezeRig(t, svcFreezes{list: []job.Freeze{activeFreeze()}, err: nil}, dropBreakFreeze)

	req := r.plan("")
	req.BreakGlass = &job.BreakGlass{Reason: "outage", Freeze: ""}
	req.UserAgent = strings.Repeat("a", audit.MaxUserAgentLen+1)

	_, err := r.svc.Start(t.Context(), actorOf("ada"), req)
	if !errors.Is(err, job.ErrFrozen) || !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("Start = %v, want ErrFrozen and ErrInvalidEntry", err)
	}

	if _, ok := errors.AsType[*job.DenialRecordedError](err); ok {
		t.Fatalf("Start = %v, want no DenialRecordedError", err)
	}

	if len(r.store.creates) != 0 || len(r.store.denials) != 0 {
		t.Fatalf("Create calls = %d, DenyStart calls = %d; want none", len(r.store.creates), len(r.store.denials))
	}
}

// The reason of a denial entry names the freeze, and stays within the limit
// of an audit reason for a freeze ID of any length. A freeze ID that is not
// valid text in a reason gives the reason with no ID.
func TestFrozenReasonStaysValid(t *testing.T) {
	t.Parallel()

	long := "frz-" + strings.Repeat("x", audit.MaxReasonLen)

	tests := []struct {
		name       string
		id         string
		wantPrefix string
		wantExact  string
	}{
		{"a freeze ID above the limit is cut", long, "a change freeze is active: frz-xxx", ""},
		{"a freeze ID with a line break is left out", "frz-1\nforged", "", "a change freeze is active"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			fr := activeFreeze()
			fr.ID = tt.id

			r := freezeRig(t, svcFreezes{list: []job.Freeze{fr}, err: nil}, allowApply)

			if _, err := r.svc.Start(t.Context(), actorOf("ada"), refreshRequest(r)); !errors.Is(err, job.ErrFrozen) {
				t.Fatalf("Start = %v, want ErrFrozen", err)
			}

			if len(r.store.denials) != 1 {
				t.Fatalf("denial entries = %d, want 1", len(r.store.denials))
			}

			checkFrozenReason(t, r.store.denials[0].Reason, tt.wantPrefix, tt.wantExact)
		})
	}
}

// checkFrozenReason fails the test unless reason is a valid audit reason
// within the limit, starts with prefix when prefix is set, and is exact when
// exact is set.
func checkFrozenReason(t *testing.T, reason, prefix, exact string) {
	t.Helper()

	if err := audit.ValidateReason(reason); err != nil || len([]rune(reason)) > audit.MaxReasonLen {
		t.Fatalf("reason of %d runes = %v; want a valid reason within %d runes", len([]rune(reason)), err,
			audit.MaxReasonLen)
	}

	if prefix != "" && !strings.HasPrefix(reason, prefix) {
		t.Fatalf("reason = %q, want the prefix %q", reason, prefix)
	}

	if exact != "" && reason != exact {
		t.Fatalf("reason = %q, want %q", reason, exact)
	}
}

// fullPages is a freeze store whose every page is full of freezes that start
// later. activeOn is the call whose page ends with the active freeze frz-1,
// or 0 for none.
type fullPages struct {
	calls    *atomic.Int32
	activeOn int32
}

func (f fullPages) CreateFreeze(context.Context, job.Freeze, namespace.Fence, audit.Entry) error {
	return nil
}

func (f fullPages) EndFreeze(context.Context, string, string, namespace.Fence, audit.Entry) error {
	return nil
}

func (f fullPages) ListFreezes(_ context.Context, _ namespace.Name, _ time.Time, page job.FreezePage,
) ([]job.Freeze, error) {
	call := f.calls.Add(1)
	out := make([]job.Freeze, page.Limit)

	for i := range out {
		out[i] = futureFreeze()
		out[i].ID = fmt.Sprintf("frz-%d-%d", call, i)
	}

	if call == f.activeOn {
		out[len(out)-1] = activeFreeze()
	}

	return out, nil
}

// Layer: the freeze gate. A namespace with more freezes than the gate reads
// fails closed with ErrTooManyFreezes, and no gate exists to call Allow on.
// The gate reads a bounded number of pages. Remove the page bound and the
// read never ends.
func TestFreezeGateWithTooManyFreezesFailsClosedWithOneDenial(t *testing.T) {
	t.Parallel()

	calls := &atomic.Int32{}
	at := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)

	gate, err := job.NewFreezeGate(t.Context(), fullPages{calls: calls, activeOn: 0}, "acme", at)
	if !errors.Is(err, job.ErrTooManyFreezes) || gate != nil {
		t.Fatalf("NewFreezeGate = %v, %v; want no gate and ErrTooManyFreezes", gate, err)
	}

	// maxFreezePages in freeze.go is 20.
	if got := calls.Load(); got != 20 {
		t.Fatalf("ListFreezes calls = %d, want 20", got)
	}

	r := freezeRig(t, fullPages{calls: &atomic.Int32{}, activeOn: 0}, allowApply)

	_, err = r.svc.Start(t.Context(), actorOf("ada"), refreshRequest(r))
	if !errors.Is(err, job.ErrTooManyFreezes) || errors.Is(err, job.ErrFrozen) {
		t.Fatalf("Start = %v, want ErrTooManyFreezes and no ErrFrozen", err)
	}

	checkFailClosedDenial(t, r, "too many")
}

// checkFailClosedDenial checks that a start that the freeze gate refused for
// a read failure made no job and wrote one denial entry with the wanted text
// in its reason.
func checkFailClosedDenial(t *testing.T, r *rig, want string) {
	t.Helper()

	if len(r.store.creates) != 0 {
		t.Fatalf("Create calls = %d, want none", len(r.store.creates))
	}

	if len(r.store.denials) != 1 {
		t.Fatalf("denial entries = %d, want 1", len(r.store.denials))
	}

	e := r.store.denials[0]
	if e.Outcome != audit.OutcomeDenied || e.Subject != "ada" || !strings.Contains(e.Reason, want) {
		t.Fatalf("denial entry = %+v, want a denied start of ada with %q in the reason", e, want)
	}

	if err := e.Validate(); err != nil {
		t.Fatalf("denial entry does not validate: %v", err)
	}
}

// The gate follows the cursor: an active freeze on the third page is found.
func TestFreezeGateFindsAnActiveFreezeOnALaterPage(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)

	gate, err := job.NewFreezeGate(t.Context(), fullPages{calls: &atomic.Int32{}, activeOn: 3}, "acme", at)
	if err != nil {
		t.Fatalf("NewFreezeGate = %v", err)
	}

	if active, found := gate.Active(); !found || active.ID != "frz-1" {
		t.Fatalf("Active = %+v, %v; want frz-1", active, found)
	}
}

// A service with no freeze store fails closed: the start is refused, no create
// happens, and one denial entry exists.
func TestStartWithNoFreezeStoreWritesOneDenial(t *testing.T) {
	t.Parallel()

	r := newRig(t, allowApply, func(cfg *job.ServiceConfig, _ *rig) { cfg.Freezes = nil })

	_, err := r.svc.Start(t.Context(), actorOf("ada"), refreshRequest(r))
	if !errors.Is(err, job.ErrNoFreezeStore) {
		t.Fatalf("Start = %v, want ErrNoFreezeStore", err)
	}

	if _, ok := errors.AsType[*job.DenialRecordedError](err); !ok {
		t.Fatalf("Start = %v, want a DenialRecordedError", err)
	}

	checkFailClosedDenial(t, r, "no freeze store")
}

// A read failure of the freeze list is not a freeze: the start fails with the
// read error, no create happens, and one denial entry exists.
func TestStartWhenTheFreezeListFailsWritesOneDenial(t *testing.T) {
	t.Parallel()

	r := freezeRig(t, svcFreezes{list: nil, err: errListDown}, allowApply)

	_, err := r.svc.Start(t.Context(), actorOf("ada"), refreshRequest(r))
	if !errors.Is(err, errListDown) {
		t.Fatalf("Start = %v, want the list error", err)
	}

	if errors.Is(err, job.ErrFrozen) {
		t.Fatalf("Start = %v, want no ErrFrozen for a read failure", err)
	}

	checkFailClosedDenial(t, r, "could not be read")
}

// Layer: the service. A break-glass start reads the active freeze before the
// gate of persist does. A read failure there refuses the start, no create
// happens, and one denial entry exists. Remove the denial write of breakGlass
// and this test fails.
func TestBreakGlassWhenTheFreezeListFailsWritesOneDenial(t *testing.T) {
	t.Parallel()

	r := freezeRig(t, svcFreezes{list: nil, err: errListDown}, allowApply)

	req := r.plan("")
	req.RequestID = "req-1"
	req.BreakGlass = &job.BreakGlass{Reason: "outage", Freeze: ""}

	_, err := r.svc.Start(t.Context(), actorOf("ada"), req)
	if !errors.Is(err, errListDown) || errors.Is(err, job.ErrFrozen) {
		t.Fatalf("Start = %v, want the list error and no ErrFrozen", err)
	}

	if _, ok := errors.AsType[*job.DenialRecordedError](err); !ok {
		t.Fatalf("Start = %v, want a DenialRecordedError", err)
	}

	checkFailClosedDenial(t, r, "could not be read")

	if e := r.store.denials[0]; e.Object != r.unit.String() || e.RequestID != "req-1" {
		t.Fatalf("denial entry = %+v, want the unit and the request ID", e)
	}
}

func TestFrozenErrorNamesTheFreeze(t *testing.T) {
	t.Parallel()

	err := error(&job.FrozenError{Freeze: "frz-3"})

	var got *job.FrozenError
	if !errors.As(err, &got) || got.Freeze != "frz-3" {
		t.Fatalf("errors.As = %+v, want the freeze frz-3", got)
	}

	if !errors.Is(err, job.ErrFrozen) {
		t.Fatal("errors.Is(err, ErrFrozen) = false, want true")
	}

	if want := job.ErrFrozen.Error() + ": frz-3"; err.Error() != want {
		t.Fatalf("Error() = %q, want %q", err.Error(), want)
	}
}
