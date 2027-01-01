package storetest

import (
	"reflect"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare"
	"opendustpan.org/opendustpan/pkg/source"
	"opendustpan.org/opendustpan/pkg/source/sourcetest"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

// SettingGapPorts are the ports of the settings that a person can make stricter,
// or replace, after a backup.
type SettingGapPorts struct {
	Filters source.Filters
	Sharing outputshare.Settings
	Units   unitsettings.Store
}

// settingGapHolder is a RestoreStore capability of the store tests.
type settingGapHolder interface {
	SettingGapPorts() SettingGapPorts
}

// RestoreAfter exports s, runs change, and restores the export into s as kind.
func RestoreAfter(t *testing.T, s RestoreStore, kind RestoreKind, change func()) {
	t.Helper()
	restoreKind(t, swapStores{src: s, dst: s}, kind, change)
}

// settingGapCases are known gaps, with the rule "open" in endedrecords.All: each
// setting that a person made stricter, or replaced, after the backup has the
// value of the backup again. The change that closes a gap turns its case round.
func settingGapCases() []carryCase {
	return []carryCase{
		{name: "a restore turns the overrides of a namespace on again", test: testRestoreTurnsNamespaceOverridesOn},
		{name: "a restore turns the overrides of a workspace on again", test: testRestoreTurnsWorkspaceOverridesOn},
		{name: "a restore brings the old source filter back", test: testRestoreWidensSourceFilter},
		{name: "a restore lets a removed approver approve again", test: testRestoreBringsApproverBack},
		{name: "a restore brings the old code location of a unit back", test: testRestoreBringsCodeLocationBack},
		{name: "a restore shares the outputs of new units again", test: testRestoreSharesNewOutputs},
	}
}

// settingGapPortsOf returns the setting ports of s.
func settingGapPortsOf(t *testing.T, s RestoreStore) SettingGapPorts {
	t.Helper()

	holder, ok := s.(settingGapHolder)
	if !ok {
		skipPartialStore(t, s)
		t.Fatal("the store keeps no settings of a namespace")
	}

	return holder.SettingGapPorts()
}

// gap is one setting: wide is its value in the backup, and strict the value
// after a person changed it.
type gap[T any] struct {
	write        func(t *testing.T, v T)
	read         func(t *testing.T) T
	wide, strict T
}

// prove restores a backup that holds the wide value over data that holds the
// strict one, and wants the wide value back.
func (g gap[T]) prove(t *testing.T, s RestoreStore, kind RestoreKind) {
	t.Helper()

	g.write(t, g.wide)

	RestoreAfter(t, s, kind, func() {
		g.write(t, g.strict)

		if got := g.read(t); !reflect.DeepEqual(got, g.strict) {
			t.Fatalf("value before the restore = %+v, want %+v", got, g.strict)
		}
	})

	if got := g.read(t); !reflect.DeepEqual(got, g.wide) {
		t.Errorf("value after the restore = %+v, want %+v: when the gap is closed, turn this case round", got, g.wide)
	}
}

func testRestoreTurnsNamespaceOverridesOn(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		s := newStore(t)
		settingGapPortsOf(t, s)
		ns := newNamespace(t, s, "acme")

		gap[namespace.Overrides]{
			wide:   namespace.Overrides{Forced: true, Unlocked: true},
			strict: namespace.Overrides{Forced: false, Unlocked: false},
			write: func(t *testing.T, v namespace.Overrides) {
				t.Helper()
				mustDo(t, "set the overrides", setOverrides(t, s, ns.Name, v, ns.Fence()))
			},
			read: func(t *testing.T) namespace.Overrides {
				t.Helper()

				got, err := s.GetNamespace(t.Context(), ns.Name)
				mustDo(t, "read the namespace", err)

				return got.Overrides
			},
		}.prove(t, s, kind)
	})
}

func testRestoreTurnsWorkspaceOverridesOn(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		s := newStore(t)
		settingGapPortsOf(t, s)

		ws, ok := s.(WorkspaceStore)
		if !ok {
			t.Fatal("the store keeps no workspaces")
		}

		ns := newWorkspaceNamespace(t, ws, "acme")
		id := createTestWorkspace(t, ws, ns, "network").ID

		gap[namespace.Overrides]{
			wide:   namespace.Overrides{Forced: true, Unlocked: true},
			strict: namespace.Overrides{Forced: false, Unlocked: false},
			write: func(t *testing.T, v namespace.Overrides) {
				t.Helper()

				w, err := s.GetWorkspaceByID(t.Context(), id)
				mustDo(t, "read the workspace", err)

				e := releaseEntry(ns.Name)
				e.Changes = audit.OverrideChanges(w.Overrides, v)
				w.Overrides = v
				w.Revision++
				mustDo(t, "save the overrides", ws.SaveWorkspaceRecording(t.Context(), w, ns.Fence(), e))
			},
			read: func(t *testing.T) namespace.Overrides {
				t.Helper()

				got, err := s.GetWorkspaceByID(t.Context(), id)
				mustDo(t, "read the workspace", err)

				return got.Overrides
			},
		}.prove(t, s, kind)
	})
}

// filterEffect is what a source filter allows and protects.
type filterEffect struct{ submodule, largeFiles, protected bool }

func testRestoreWidensSourceFilter(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		s := newStore(t)
		filters := settingGapPortsOf(t, s).Filters
		ns := newNamespace(t, s, "acme")

		const address = "https://git.example.com/platform/modules"

		gap[filterEffect]{
			wide:   filterEffect{submodule: true, largeFiles: true, protected: true},
			strict: filterEffect{submodule: false, largeFiles: false, protected: false},
			write: func(t *testing.T, v filterEffect) {
				t.Helper()

				f := source.Filter{Submodules: nil, LargeFiles: nil, FailOnDenied: false, ProtectedBranches: nil}
				if v.submodule {
					f.Submodules, f.LargeFiles = []source.URLPattern{address}, []source.URLPattern{address}
					f.ProtectedBranches = []string{"release"}
				}

				text, err := source.EncodeFilter(f)
				mustDo(t, "encode the filter", err)
				mustDo(t, "set the filter", filters.SetFilter(
					t.Context(), ns.Name, f, ns.Fence(), sourcetest.EntryForFilter(ns.Fence(), text),
				))
			},
			read: func(t *testing.T) filterEffect {
				t.Helper()

				f, err := filters.Filter(t.Context(), ns.Name)
				mustDo(t, "read the filter", err)

				return filterEffect{
					submodule: f.AllowsSubmodule(address), largeFiles: f.AllowsLargeFiles(address),
					protected: f.Protects("release"),
				}
			},
		}.prove(t, s, kind)
	})
}

func testRestoreBringsApproverBack(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		s := newStore(t)
		settingGapPortsOf(t, s)

		gates, ok := s.(gate.Store)
		if !ok {
			t.Fatal("the store keeps no approval rules")
		}

		ns := newNamespace(t, s, "acme")
		scope := gate.NamespaceScope(ns.Name)
		version := int64(0)

		gap[[]string]{
			wide:   []string{"alice", "mallory"},
			strict: []string{"alice"},
			write: func(t *testing.T, users []string) {
				t.Helper()

				rule := gate.ApprovalRule{
					Scope: scope, ID: "review", Version: version, Count: 1, FreshAuth: gate.NoFreshAuth(),
					Approvers: gate.Approvers{
						Groups:     nil,
						GroupIDs:   nil,
						Users:      users,
						UnitOwners: false,
						UserIDs:    nil,
						MachineIDs: nil,
						HumansOnly: false,
					},
					AuthorMayApprove: false, Timeout: 0,
				}

				stored, err := gates.ApprovalRules().Put(
					t.Context(), rule, version, ns.Fence(), gateEntry(ns.Name, "namespace:manage-gates"),
				)
				mustDo(t, "put the approval rule", err)

				version = stored
			},
			read: func(t *testing.T) []string {
				t.Helper()

				got, err := gates.ApprovalRules().Get(t.Context(), scope, "review")
				mustDo(t, "read the approval rule", err)

				return slices.Clone(got.Approvers.Users)
			},
		}.prove(t, s, kind)
	})
}

func testRestoreBringsCodeLocationBack(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		s := newStore(t)
		units := settingGapPortsOf(t, s).Units
		ns := newNamespace(t, s, "acme")
		st := mustCreateStack(t, s, ns, "prod")

		unit, err := identity.UnitObject("pulumi", ns.Name, "web/prod")
		mustDo(t, "make the unit reference", err)

		unit = unit.WithUnitID(st.ID.String())
		version := int64(0)

		location := func(repository, ref string) unitsettings.CodeLocation {
			return unitsettings.CodeLocation{Connection: "", Repository: repository, Ref: ref, Directory: ""}
		}

		gap[unitsettings.CodeLocation]{
			wide:   location("acme/old", "legacy"),
			strict: location("acme/new", "main"),
			write: func(t *testing.T, v unitsettings.CodeLocation) {
				t.Helper()

				var record unitsettings.Settings

				record.Unit, record.CodeLocation = unit, v

				got, err := units.Put(
					t.Context(), &record, version, ns.Fence(), lifecycleEntry(ns.Name, "unit:define-steps"),
				)
				mustDo(t, "put the unit settings", err)

				version = got.Settings.Version
			},
			read: func(t *testing.T) unitsettings.CodeLocation {
				t.Helper()

				got, err := units.Get(t.Context(), unit)
				mustDo(t, "read the unit settings", err)

				return got.CodeLocation
			},
		}.prove(t, s, kind)
	})
}

func testRestoreSharesNewOutputs(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		s := newStore(t)
		sharing := settingGapPortsOf(t, s).Sharing
		ns := newNamespace(t, s, "acme")

		gap[outputshare.Default]{
			wide:   outputshare.DefaultNamespace,
			strict: outputshare.DefaultNobody,
			write: func(t *testing.T, v outputshare.Default) {
				t.Helper()
				mustDo(t, "set the output sharing default", sharing.SetSetting(
					t.Context(), ns.Name, v, ns.Fence(), lifecycleEntry(ns.Name, "namespace:manage-output-sharing"),
				))
			},
			read: func(t *testing.T) outputshare.Default {
				t.Helper()

				got, err := sharing.Setting(t.Context(), ns.Name)
				mustDo(t, "read the output sharing default", err)

				return got
			},
		}.prove(t, s, kind)
	})
}
