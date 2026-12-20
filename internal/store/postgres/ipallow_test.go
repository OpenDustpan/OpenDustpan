package postgres_test

import (
	"errors"
	"os"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestNamespacesWithListRefusesAnInvalidName checks the read refuses a stored
// name that no create path accepts, and returns no partial list.
func TestNamespacesWithListRefusesAnInvalidName(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	cases := []struct {
		name    string
		hostile string
	}{
		{name: "a name with a space", hostile: "bad name"},
		{name: "a name that starts with a dot", hostile: ".bad"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkNamespacesWithListRefusesAnInvalidName(t, open(t, base), tc.hostile)
		})
	}
}

// checkNamespacesWithListRefusesAnInvalidName runs one hostile name against a
// fresh store.
func checkNamespacesWithListRefusesAnInvalidName(t *testing.T, s *postgres.Store, hostile string) {
	t.Helper()

	ns := namespace.Name("acme")
	fence := ensureNamespace(t, s, ns)

	list, err := ipallow.ParseList([]string{"192.0.2.0/24"})
	if err != nil {
		t.Fatalf("parse list: %v", err)
	}

	setErr := storetest.SetIPAllowlist(t.Context(), s.SettingStore(), storetest.IPAllowlistChange{
		Namespace: ns, List: list, Fence: fence, Entry: namespacesWithListEntry(ns),
	})
	if setErr != nil {
		t.Fatalf("set IP allowlist: %v", setErr)
	}

	plantErr := s.ExecForTest(t.Context(), `UPDATE namespaces SET name = $1 WHERE name = $2`, hostile, ns.String())
	if plantErr != nil {
		t.Fatalf("plant hostile name: %v", plantErr)
	}

	got, err := s.NamespacesWithList(t.Context())
	if !errors.Is(err, namespace.ErrInvalidName) {
		t.Fatalf("NamespacesWithList error = %v, want ErrInvalidName", err)
	}

	if got != nil {
		t.Fatalf("NamespacesWithList = %v, want nil", got)
	}
}

// TestNamespacesWithListRefusesAnInvalidList checks the read refuses a stored
// list that the set path never writes, and returns no partial list.
func TestNamespacesWithListRefusesAnInvalidList(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	cases := []struct {
		name    string
		hostile string
	}{
		{name: "an entry that is not an address", hostile: "not-an-address"},
		{name: "an empty entry", hostile: "192.0.2.0/24,"},
		{name: "a prefix length out of range", hostile: "192.0.2.0/33"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkNamespacesWithListRefusesAnInvalidList(t, open(t, base), tc.hostile)
		})
	}
}

// checkNamespacesWithListRefusesAnInvalidList runs one hostile list against a
// fresh store.
func checkNamespacesWithListRefusesAnInvalidList(t *testing.T, s *postgres.Store, hostile string) {
	t.Helper()

	ns := namespace.Name("acme")
	fence := ensureNamespace(t, s, ns)

	list, err := ipallow.ParseList([]string{"192.0.2.0/24"})
	if err != nil {
		t.Fatalf("parse list: %v", err)
	}

	setErr := storetest.SetIPAllowlist(t.Context(), s.SettingStore(), storetest.IPAllowlistChange{
		Namespace: ns, List: list, Fence: fence, Entry: namespacesWithListEntry(ns),
	})
	if setErr != nil {
		t.Fatalf("set IP allowlist: %v", setErr)
	}

	plantErr := s.ExecForTest(
		t.Context(),
		`UPDATE settings SET value = $1 WHERE key = 'ipAllowlist.namespace' AND scope_id = (SELECT id FROM namespaces WHERE name = $2)`,
		hostile,
		ns.String(),
	)
	if plantErr != nil {
		t.Fatalf("plant hostile list: %v", plantErr)
	}

	got, err := s.NamespacesWithList(t.Context())
	if !errors.Is(err, ipallow.ErrInvalidList) {
		t.Fatalf("NamespacesWithList error = %v, want ErrInvalidList", err)
	}

	if got != nil {
		t.Fatalf("NamespacesWithList = %v, want nil", got)
	}
}

// TestNamespaceListRefusesAnInvalidValue checks the read of one list refuses
// a stored value of the setting that the settings path never writes, so the
// gate denies (fail closed) and does not read the value as no list.
func TestNamespaceListRefusesAnInvalidValue(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	for _, hostile := range []string{"not-an-address", "192.0.2.0/24,", "192.0.2.0/33", ","} {
		t.Run(hostile, func(t *testing.T) {
			t.Parallel()

			s := open(t, base)
			ns := namespace.Name("acme")
			fence := ensureNamespace(t, s, ns)

			list, err := ipallow.ParseList([]string{"192.0.2.0/24"})
			if err != nil {
				t.Fatalf("parse list: %v", err)
			}

			setErr := storetest.SetIPAllowlist(t.Context(), s.SettingStore(), storetest.IPAllowlistChange{
				Namespace: ns, List: list, Fence: fence, Entry: namespacesWithListEntry(ns),
			})
			if setErr != nil {
				t.Fatalf("set IP allowlist: %v", setErr)
			}

			plantErr := s.ExecForTest(t.Context(),
				`UPDATE settings SET value = $1 WHERE key = 'ipAllowlist.namespace' AND `+
					`scope_id = (SELECT id FROM namespaces WHERE name = $2)`, hostile, ns.String())
			if plantErr != nil {
				t.Fatalf("plant hostile list: %v", plantErr)
			}

			if _, err := s.NamespaceList(t.Context(), ns); !errors.Is(err, ipallow.ErrInvalidList) {
				t.Fatalf("NamespaceList error = %v, want ErrInvalidList", err)
			}
		})
	}
}

// namespacesWithListEntry returns a valid audit entry for a list change in ns.
func namespacesWithListEntry(ns namespace.Name) audit.Entry {
	return audit.Entry{
		At:            time.UnixMilli(1_700_000_000_000).UTC(),
		Namespace:     ns,
		Subject:       "alice@example.com",
		IDPSubject:    "",
		TokenID:       "",
		Action:        "namespace:set-ip-allowlist",
		Object:        ns.String(),
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "192.0.2.1",
		UserAgent:     "storetest",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}
