package setting_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/setting"
)

// newNamespaceKeyService returns a service over the declaration of the list
// of a namespace and a store with the namespace acme.
func newNamespaceKeyService(t *testing.T) (*setting.Service, *memStore) {
	t.Helper()

	reg, err := setting.NewRegistry(ipallow.NamespaceSettingDeclarations())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	m := newMemStore()
	m.failover["acme"] = 1

	now := func() time.Time { return time.UnixMilli(1_700_000_000_123) }

	return setting.NewService(m, reg, nil, fakeNamespaces{failover: m.failover}, now), m
}

// manyEntries returns a list of n distinct IPv4 addresses.
func manyEntries(n int) string {
	items := make([]string, 0, n)
	for i := range n {
		items = append(items, fmt.Sprintf("10.0.%d.%d", i/256, i%256))
	}

	return strings.Join(items, ",")
}

// TestNamespaceKeyRefusesBadValues is the hostile table of the service layer
// for the value of ipAllowlist.namespace. Each row sends one value to the
// service, as if the HTTP handler had already failed. A refused value stores
// nothing and writes no audit entry.
func TestNamespaceKeyRefusesBadValues(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		value string
	}{
		{name: "an entry that is not an address", value: "not-a-cidr"},
		{name: "a prefix length out of range", value: "10.0.0.0/33"},
		{name: "an empty entry", value: "10.0.0.0/8,"},
		{name: "an empty list", value: ""},
		{name: "65 entries", value: manyEntries(ipallow.MaxEntries + 1)},
		{name: "a value over 4096 bytes", value: boundaryList(t, "::", 4097)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			svc, m := newNamespaceKeyService(t)

			req := request("acme")
			req.Fresh = setting.FreshStepPassed

			patch := setting.Patch{{Key: ipallow.SettingNamespace, Value: tc.value, Delete: false}}

			_, err := svc.Patch(t.Context(), setting.NamespaceScope("acme"), patch, req)
			if !errors.Is(err, setting.ErrInvalidValue) {
				t.Fatalf("Patch of %q = %v, want ErrInvalidValue", tc.value, err)
			}

			checkNamespaceUnchanged(t, m, 0, "")
		})
	}
}

// TestNamespaceKeyFreshStep is the hostile table of the fresh step of the
// list of a namespace. The first list and a narrower list need no step. A
// wider list, a list beside the old one and the delete of a list need it, and
// without it the service stores nothing.
func TestNamespaceKeyFreshStep(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		stored   string
		edit     setting.Edit
		wantStep bool
	}{
		{
			name: "the first list", stored: "",
			edit:     setting.Edit{Key: ipallow.SettingNamespace, Value: "10.0.0.0/8", Delete: false},
			wantStep: false,
		},
		{
			name: "a narrower list", stored: "10.0.0.0/8",
			edit:     setting.Edit{Key: ipallow.SettingNamespace, Value: "10.1.0.0/16", Delete: false},
			wantStep: false,
		},
		{
			name: "the same list", stored: "10.0.0.0/8",
			edit:     setting.Edit{Key: ipallow.SettingNamespace, Value: "10.0.0.0/8", Delete: false},
			wantStep: false,
		},
		{
			name: "a wider list", stored: "10.1.0.0/16",
			edit:     setting.Edit{Key: ipallow.SettingNamespace, Value: "10.0.0.0/8", Delete: false},
			wantStep: true,
		},
		{
			name: "a list beside the old one", stored: "10.0.0.0/8",
			edit:     setting.Edit{Key: ipallow.SettingNamespace, Value: "192.0.2.0/24", Delete: false},
			wantStep: true,
		},
		{
			name: "the delete of the list", stored: "10.0.0.0/8",
			edit:     setting.Edit{Key: ipallow.SettingNamespace, Value: "", Delete: true},
			wantStep: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			svc, m := newNamespaceKeyService(t)
			revision := seedNamespaceList(t, svc, tc.stored)

			req := request("acme")
			req.IfMatch = revision

			_, err := svc.Patch(t.Context(), setting.NamespaceScope("acme"), setting.Patch{tc.edit}, req)
			if !tc.wantStep {
				if err != nil {
					t.Fatalf("Patch with no fresh step = %v, want no error", err)
				}

				return
			}

			if !errors.Is(err, setting.ErrFreshStepRequired) {
				t.Fatalf("Patch with no fresh step = %v, want ErrFreshStepRequired", err)
			}

			checkNamespaceUnchanged(t, m, revision, tc.stored)
		})
	}
}

// seedNamespaceList stores value as the list of acme with a fresh step and
// returns the revision. An empty value stores nothing.
func seedNamespaceList(t *testing.T, svc *setting.Service, value string) int64 {
	t.Helper()

	if value == "" {
		return 0
	}

	req := request("acme")
	req.Fresh = setting.FreshStepPassed

	res, err := svc.Patch(t.Context(), setting.NamespaceScope("acme"),
		setting.Patch{{Key: ipallow.SettingNamespace, Value: value, Delete: false}}, req)
	if err != nil {
		t.Fatalf("seed the list %q: %v", value, err)
	}

	return res.Resource.Revision
}

// checkNamespaceUnchanged fails the test unless the settings of acme hold the
// revision and the list value, with no value when list is empty.
func checkNamespaceUnchanged(t *testing.T, m *memStore, revision int64, list string) {
	t.Helper()

	stored, err := m.Load(t.Context(), setting.NamespaceScope("acme"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	got, has := stored.Values[ipallow.SettingNamespace]
	if stored.Revision != revision || got != list || has != (list != "") {
		t.Fatalf("stored = %+v, want revision %d and the list %q", stored, revision, list)
	}

	if entries := len(m.entries["acme"]); entries != int(revision) {
		t.Fatalf("audit entries = %d, want %d", entries, revision)
	}
}

// TestNamespaceKeyIsOnlyANamespaceSetting checks that the installation scope
// has no key ipAllowlist.namespace, so the key cannot hold a list for the
// installation.
func TestNamespaceKeyIsOnlyANamespaceSetting(t *testing.T) {
	t.Parallel()

	svc, m := newNamespaceKeyService(t)

	req := request("@server")
	req.Fresh = setting.FreshStepPassed

	_, err := svc.Patch(t.Context(), setting.InstallationScope(),
		setting.Patch{{Key: ipallow.SettingNamespace, Value: "10.0.0.0/8", Delete: false}}, req)
	if !errors.Is(err, setting.ErrUnknownKey) {
		t.Fatalf("Patch of the installation = %v, want ErrUnknownKey", err)
	}

	checkNothingWritten(t, m)
}
