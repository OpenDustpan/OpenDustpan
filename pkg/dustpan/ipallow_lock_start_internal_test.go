package dustpan

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/setting"
)

// errLockTestDown is the error of the stores of these tests.
var errLockTestDown = errors.New("store down")

// failingServerAudit is an audit.ServerStore whose append fails.
type failingServerAudit struct{}

// AppendServer implements audit.ServerStore.
func (failingServerAudit) AppendServer(context.Context, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, errLockTestDown
}

// unreadableSettingStore is a setting.Store whose read fails.
type unreadableSettingStore struct{ fixedSettingStore }

// Load implements setting.Store.
func (unreadableSettingStore) Load(context.Context, setting.Scope) (setting.Stored, error) {
	return setting.Stored{}, errLockTestDown
}

// lockedOffStart returns the start record of a lock to off over store, with
// audit as the audit store of the installation scope.
func lockedOffStart(store setting.Store, auditStore audit.ServerStore) ipAllowlistLockStart {
	off := false
	cfg := defaultSettings()
	cfg.settingsConfig.store = store
	cfg.ipAllowlists = &ipAllowlistSettings{store: nil, lock: &off, includeBootstrap: false}

	return ipAllowlistLockStart{settings: newSettingService(cfg, nil), audit: auditStore}
}

// testServerWith returns a server that has only what recordIPAllowlistLock uses.
func testServerWith(start ipAllowlistLockStart) *Server {
	srv := new(Server)
	srv.logger = slog.New(slog.DiscardHandler)
	srv.now = time.Now
	srv.ipLock = start

	return srv
}

// TestRecordIPAllowlistLockNeedsAnAuditStore proves that the start stops when
// the lists are locked off and the server has no audit store of the
// installation scope: the lists are never locked off with no record.
func TestRecordIPAllowlistLockNeedsAnAuditStore(t *testing.T) {
	t.Parallel()

	srv := testServerWith(lockedOffStart(fixedSettingStore{}, nil))

	if err := srv.recordIPAllowlistLock(t.Context()); !errors.Is(err, errIPAllowlistLockNoAudit) {
		t.Fatalf("recordIPAllowlistLock with no audit store = %v, want errIPAllowlistLockNoAudit", err)
	}
}

// TestRecordIPAllowlistLockStopsOnAFailedAppend proves that the start stops
// when the entry of the lock cannot be written.
func TestRecordIPAllowlistLockStopsOnAFailedAppend(t *testing.T) {
	t.Parallel()

	srv := testServerWith(lockedOffStart(fixedSettingStore{}, failingServerAudit{}))

	if err := srv.recordIPAllowlistLock(t.Context()); !errors.Is(err, errLockTestDown) {
		t.Fatalf("recordIPAllowlistLock with a failed append = %v, want the cause", err)
	}
}

// TestRecordIPAllowlistLockStopsOnAFailedRead proves that the start stops when
// the switch cannot be read: it does not start with a lock that it cannot see.
func TestRecordIPAllowlistLockStopsOnAFailedRead(t *testing.T) {
	t.Parallel()

	srv := testServerWith(
		lockedOffStart(unreadableSettingStore{fixedSettingStore: fixedSettingStore{}}, failingServerAudit{}),
	)

	if err := srv.recordIPAllowlistLock(t.Context()); !errors.Is(err, errLockTestDown) {
		t.Fatalf("recordIPAllowlistLock with an unreadable switch = %v, want the cause", err)
	}
}

// TestIPAllowlistSwitchFailsClosedOnAnUnreadableStore proves that the switch
// that the gates read returns the error of the settings store, so the gate
// denies, and that a server with no settings has the switch off.
func TestIPAllowlistSwitchFailsClosedOnAnUnreadableStore(t *testing.T) {
	t.Parallel()

	cfg := defaultSettings()
	cfg.settingsConfig.store = unreadableSettingStore{fixedSettingStore: fixedSettingStore{}}

	if _, err := ipAllowlistSwitch(cfg)(t.Context()); !errors.Is(err, errLockTestDown) {
		t.Fatalf("switch with an unreadable store = %v, want the cause", err)
	}

	none := defaultSettings()

	on, err := ipAllowlistSwitch(none)(t.Context())
	if err != nil || on {
		t.Fatalf("switch with no settings = %v, %v; want off and no error", on, err)
	}
}
