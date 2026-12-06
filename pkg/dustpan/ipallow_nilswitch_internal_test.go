package dustpan

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// unusedAllowStore is an ipallow.Store that must not be called: a gate with no switch
// denies before it reads any list.
type unusedAllowStore struct{ ipallow.Store }

// allowAllAuthorizer allows every action and lists every object, so that a gate
// that falls back to it shows as an allow.
type allowAllAuthorizer struct{}

func (allowAllAuthorizer) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return nil
}

func (allowAllAuthorizer) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Every(), nil
}

// TestAllowlistGateWithNilSwitchDenies proves that the two gate builders deny
// at each entry when the switch is nil, and never fall back to next or to no
// gate. Each guard fails this test when it is removed: the denyAuthorizer
// branch of allowlistGate and the denyAddressGate branch of
// allowlistAddressGate.
func TestAllowlistGateWithNilSwitchDenies(t *testing.T) {
	t.Parallel()

	allow := &ipAllowlistSettings{store: unusedAllowStore{Store: nil}, lock: nil, includeBootstrap: false}
	ctx := context.Background()
	var principal identity.Principal
	obj := identity.NamespaceObject("acme")

	gate := allowlistGate(allowAllAuthorizer{}, allow, nil, nil)

	if err := gate.Authorize(ctx, principal, identity.ActionNamespaceRead, obj); !errors.Is(err, errNoSwitch(t)) {
		t.Fatalf("Authorize with a nil switch = %v, want the no-switch error", err)
	}

	if _, err := gate.ListObjects(ctx, principal, identity.ActionNamespaceRead); !errors.Is(err, errNoSwitch(t)) {
		t.Fatalf("ListObjects with a nil switch = %v, want the no-switch error", err)
	}

	address := allowlistAddressGate(allow, nil, nil)
	if address == nil {
		t.Fatal("allowlistAddressGate with a nil switch = nil, want a gate that denies")
	}

	if err := address.CheckAddress(ctx, "acme"); !errors.Is(err, errNoSwitch(t)) {
		t.Fatalf("CheckAddress with a nil switch = %v, want the no-switch error", err)
	}
}

// errNoSwitch returns the error that NewGate gives for a nil switch.
func errNoSwitch(t *testing.T) error {
	t.Helper()

	_, err := ipallow.NewGate(nil, unusedAllowStore{Store: nil}, nil, false, nil)
	if err == nil {
		t.Fatal("NewGate with a nil switch = nil, want an error")
	}

	return err
}

// errSwitchTestDown is the cause of the failed switch read in the tests.
var errSwitchTestDown = errors.New("settings store down")

// recordingNamespaceStore is a namespace store that also keeps the audit
// entries of the installation scope.
type recordingNamespaceStore struct {
	namespace.Store

	entries   []audit.Entry
	appendErr error
}

// AppendServer implements audit.ServerStore.
func (s *recordingNamespaceStore) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	s.entries = append(s.entries, e)

	return e, s.appendErr
}

// TestIPAllowlistSwitchErrorWritesAnAuditEntry proves that a failed switch
// read leaves one failure entry in the installation scope. It fails when the
// recorder writes only the log line.
func TestIPAllowlistSwitchErrorWritesAnAuditEntry(t *testing.T) {
	t.Parallel()

	store := &recordingNamespaceStore{Store: nil, entries: nil, appendErr: nil}
	cfg := defaultSettings()
	cfg.logger = slog.New(slog.DiscardHandler)
	cfg.namespaceStore = store

	ipAllowlistSwitchError(cfg)(t.Context(), errSwitchTestDown)

	if len(store.entries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(store.entries))
	}

	if got := store.entries[0].Outcome; got != audit.OutcomeFailure {
		t.Fatalf("outcome = %q, want %q", got, audit.OutcomeFailure)
	}
}
