package dustpan

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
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

	return ipAllowlistLockStart{
		namespaces: &pruneNamespaceList{Store: nil, names: nil},
		settings:   newSettingService(cfg, nil),
		audit:      auditStore,
	}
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

// storedValuesSettingStore is a setting.Store that holds database values and
// never writes.
type storedValuesSettingStore struct {
	fixedSettingStore

	values map[string]string
}

// Load implements setting.Store.
func (s storedValuesSettingStore) Load(context.Context, setting.Scope) (setting.Stored, error) {
	return setting.Stored{Values: s.values, Revision: 1, Digest: ""}, nil
}

// recordingServerAudit is an audit.ServerStore that keeps each entry.
type recordingServerAudit struct{ entries *[]audit.Entry }

// AppendServer implements audit.ServerStore.
func (r recordingServerAudit) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	*r.entries = append(*r.entries, e)

	return e, nil
}

// lockedOnStart returns the start record of a lock to on over store, with
// auditStore as the audit store of the installation scope.
func lockedOnStart(store setting.Store, auditStore audit.ServerStore) ipAllowlistLockStart {
	return lockedOnStartWith(store, nil, auditStore)
}

// lockedOnStartWith is lockedOnStart with the static layer static under the
// lock. A static layer value is not checked by the setting declaration, so a
// list that does not decode can reach the check of the start only through it.
func lockedOnStartWith(store setting.Store, static setting.Static, auditStore audit.ServerStore) ipAllowlistLockStart {
	on := true
	cfg := defaultSettings()
	cfg.settingsConfig.store = store
	cfg.settingsConfig.static = static
	cfg.ipAllowlists = &ipAllowlistSettings{store: nil, lock: &on, includeBootstrap: false}

	return ipAllowlistLockStart{
		namespaces: &pruneNamespaceList{Store: nil, names: nil},
		settings:   newSettingService(cfg, nil),
		audit:      auditStore,
	}
}

// TestRecordIPAllowlistLockRefusesALockOnWithAnUnusableList sends the hostile
// states of the installation list directly to the check of the start: a lock
// to on with no list, and a stored list that does not pass the check of the
// setting. Each refuses the start, also with no audit store and with an audit
// store whose append fails: the refusal does not rely on the record.
func TestRecordIPAllowlistLockRefusesALockOnWithAnUnusableList(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		store  setting.Store
		static setting.Static
	}{
		{"no list", fixedSettingStore{}, nil},
		{"an empty list", storedValuesSettingStore{
			fixedSettingStore: fixedSettingStore{}, values: map[string]string{ipallow.SettingInstallation: ""},
		}, nil},
		{"a stored list that does not decode", storedValuesSettingStore{
			fixedSettingStore: fixedSettingStore{},
			values:            map[string]string{ipallow.SettingInstallation: "not-a-cidr"},
		}, nil},
		{"a static list that does not decode", fixedSettingStore{}, settingtest.StaticMap{
			ipallow.SettingInstallation: settingtest.File("not-a-cidr"),
		}},
	}

	audits := map[string]func() audit.ServerStore{
		"no audit store":     func() audit.ServerStore { return nil },
		"a failing audit":    func() audit.ServerStore { return failingServerAudit{} },
		"a recording audits": func() audit.ServerStore { return recordingServerAudit{entries: new([]audit.Entry)} },
	}

	for _, tt := range tests {
		for auditName, newAudit := range audits {
			t.Run(tt.name+" with "+auditName, func(t *testing.T) {
				t.Parallel()

				srv := testServerWith(lockedOnStartWith(tt.store, tt.static, newAudit()))

				err := srv.recordIPAllowlistLock(t.Context())
				if !errors.Is(err, errIPAllowlistLockout) {
					t.Fatalf("recordIPAllowlistLock = %v, want errIPAllowlistLockout", err)
				}

				if !strings.Contains(err.Error(), ipallow.SettingInstallation) {
					t.Fatalf("error %q does not name %s", err, ipallow.SettingInstallation)
				}
			})
		}
	}
}

// TestRecordIPAllowlistLockoutWritesADeniedEntry proves that the refusal of
// the start writes one entry with the outcome denied.
func TestRecordIPAllowlistLockoutWritesADeniedEntry(t *testing.T) {
	t.Parallel()

	var entries []audit.Entry

	srv := testServerWith(lockedOnStart(fixedSettingStore{}, recordingServerAudit{entries: &entries}))

	if err := srv.recordIPAllowlistLock(t.Context()); !errors.Is(err, errIPAllowlistLockout) {
		t.Fatalf("recordIPAllowlistLock = %v, want errIPAllowlistLockout", err)
	}

	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied || entries[0].Kind != audit.KindSecurity {
		t.Fatalf("entries = %+v, want one security entry with outcome denied", entries)
	}
}

// TestRecordIPAllowlistLockOnWithAListStarts proves that the check refuses
// only the lockout: a lock to on with a usable list starts, and writes no
// entry.
func TestRecordIPAllowlistLockOnWithAListStarts(t *testing.T) {
	t.Parallel()

	var entries []audit.Entry

	store := storedValuesSettingStore{
		fixedSettingStore: fixedSettingStore{},
		values:            map[string]string{ipallow.SettingInstallation: "198.51.100.0/24"},
	}
	srv := testServerWith(lockedOnStart(store, recordingServerAudit{entries: &entries}))

	if err := srv.recordIPAllowlistLock(t.Context()); err != nil || len(entries) != 0 {
		t.Fatalf("recordIPAllowlistLock = %v with %d entries, want nil and none", err, len(entries))
	}
}

type failedInheritedSync struct{ fixedSettingStore }

func (failedInheritedSync) SyncInherited(context.Context, string) error { return errLockTestDown }

func TestRecordIPAllowlistLockRequiresRevision(t *testing.T) {
	t.Parallel()
	var entries []audit.Entry
	store := failedInheritedSync{fixedSettingStore: fixedSettingStore{}}
	srv := testServerWith(lockedOffStart(store, recordingServerAudit{entries: &entries}))
	if err := srv.recordIPAllowlistLock(t.Context()); !errors.Is(err, errLockTestDown) {
		t.Fatalf("record the lock = %v, want the sync error", err)
	}
}
