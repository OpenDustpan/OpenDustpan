package storetest

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/audit/audittest"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/setting"
)

// IPAllowlistStore is every port the IP allowlist suite exercises: namespaces
// for fixtures, ipallow.Store under test, audit.Store for the chain contract,
// and the portable export with stage and apply for the backup round trip.
type IPAllowlistStore interface {
	namespace.Store
	ipallow.Store
	audit.Store
	backup.PortableExporter
	backup.PortableStager
	backup.Applier
}

// IPAllowlistFixture is a store of the suite with its settings store, the one
// write path of the list of a namespace.
type IPAllowlistFixture struct {
	IPAllowlistStore

	Settings setting.Store
}

// IPAllowlistFactory returns a fresh, empty store for one subtest.
type IPAllowlistFactory func(t *testing.T) IPAllowlistFixture

// RunIPAllowlist executes the conformance suite of the IP allowlist port
// (ipallow.Store) against stores produced by newStore.
func RunIPAllowlist(t *testing.T, newStore IPAllowlistFactory) {
	t.Helper()

	cases := []struct {
		test func(t *testing.T, s IPAllowlistFixture)
		name string
	}{
		{name: "a new namespace has no rule", test: testIPAllowlistNewNamespaceEmpty},
		{name: "set then get round trips IPv4 and IPv6", test: testIPAllowlistRoundTrip},
		{name: "set replaces the list", test: testIPAllowlistReplace},
		{name: "the list is the setting of the namespace", test: testIPAllowlistIsTheSetting},
		{name: "the longest list is stored whole", test: testIPAllowlistLongestList},
		{name: "a list write runs no count of working break-glass accounts", test: testIPAllowlistNoBreakGlassCount},
		{name: "the zero list removes the rule", test: testIPAllowlistZeroRemoves},
		{name: "no namespace has a list", test: testIPAllowlistNamespacesWithListEmpty},
		{name: "two namespaces with a list and one without", test: testIPAllowlistNamespacesWithListOrder},
		{name: "a removed list leaves no namespace", test: testIPAllowlistNamespacesWithListRemoved},
		{name: "a namespace without a list sorts first", test: testIPAllowlistNamespacesWithListSkipsEmpty},
		{name: "each namespace comes with its own list", test: testIPAllowlistNamespacesWithListCarriesList},
		{name: "a replaced list comes back as the new list", test: testIPAllowlistNamespacesWithListReplaced},
		{name: "the limit of namespaces with a list is read whole", test: testIPAllowlistNamespacesWithListAtLimit},
		{name: "one past the limit is ErrTooManyLists", test: testIPAllowlistNamespacesWithListPastLimit},
		{name: "an unknown namespace is ErrNotFound", test: testIPAllowlistUnknownNamespace},
		{name: "a stale fence is ErrFenced and writes nothing", test: testIPAllowlistStaleFence},
		{name: "the audit entry joins the chain of the namespace", test: testIPAllowlistAuditEntry},
		{name: "an invalid entry changes nothing", test: testIPAllowlistInvalidEntry},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newStore(t))
		})
	}

	t.Run("a backup export and import carry the list", func(t *testing.T) {
		t.Parallel()
		testIPAllowlistBackupRoundTrip(t, newStore)
	})
}

// ipAllowlistEntry returns the audit entry the suite passes for a list change
// in ns: a change at the fixed time, which the store appends in the write
// transaction.
func ipAllowlistEntry(ns namespace.Name) audit.Entry {
	return audit.Entry{
		At:            now(),
		Namespace:     ns,
		Subject:       "alice@example.com",
		IDPSubject:    "",
		ObjectID:      "",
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

// mustSetIPAllowlist parses items and stores them for ns with the fence of
// ns, failing the test on error.
func mustSetIPAllowlist(
	t *testing.T, s IPAllowlistFixture, ns namespace.Namespace, items []string, e audit.Entry,
) ipallow.List {
	t.Helper()

	l, err := ipallow.ParseList(items)
	if err != nil {
		t.Fatalf("parse list %q: %v", items, err)
	}

	err = SetIPAllowlist(t.Context(), s.Settings, IPAllowlistChange{
		Namespace: ns.Name, List: l, Fence: ns.Fence(), Entry: e,
	})
	if err != nil {
		t.Fatalf("set list %q: %v", items, err)
	}

	return l
}

// auditTotal returns the entry count of the chain of ns.
func auditTotal(t *testing.T, s IPAllowlistFixture, ns namespace.Name) int64 {
	t.Helper()

	entries := audittest.All(t, s, ns)

	return int64(len(entries))
}

// testIPAllowlistNewNamespaceEmpty checks a new namespace holds the zero List.
func testIPAllowlistNewNamespaceEmpty(t *testing.T, s IPAllowlistFixture) {
	t.Helper()

	ns := newNamespace(t, s, "acme")

	got, err := s.NamespaceList(t.Context(), ns.Name)
	if err != nil {
		t.Fatalf("get list: %v", err)
	}

	if !got.IsEmpty() {
		t.Fatalf("list of a new namespace = %v, want no rule", got.Strings())
	}
}

// testIPAllowlistRoundTrip checks a set list reads back with IPv4 and IPv6
// entries.
func testIPAllowlistRoundTrip(t *testing.T, s IPAllowlistFixture) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	want := mustSetIPAllowlist(t, s, ns, []string{"10.0.0.0/8", "2001:db8::/32"}, ipAllowlistEntry(ns.Name))

	got, err := s.NamespaceList(t.Context(), ns.Name)
	if err != nil {
		t.Fatalf("get list: %v", err)
	}

	if got.Encode() != want.Encode() {
		t.Fatalf("list = %q, want %q", got.Encode(), want.Encode())
	}
}

// testIPAllowlistIsTheSetting checks that the list of a namespace is the
// value of the setting ipallow.SettingNamespace in the settings of the
// namespace, and that the settings of another namespace hold no list.
func testIPAllowlistIsTheSetting(t *testing.T, s IPAllowlistFixture) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	other := newNamespace(t, s, "beta")
	want := mustSetIPAllowlist(t, s, ns, []string{"10.0.0.0/8"}, ipAllowlistEntry(ns.Name))

	stored, err := s.Settings.Load(t.Context(), setting.NamespaceScope(ns.Name))
	if err != nil {
		t.Fatalf("load the settings of the namespace: %v", err)
	}

	if got := stored.Values[ipallow.SettingNamespace]; got != want.Encode() {
		t.Fatalf("setting %s = %q, want %q", ipallow.SettingNamespace, got, want.Encode())
	}

	otherList, err := s.NamespaceList(t.Context(), other.Name)
	if err != nil {
		t.Fatalf("get the list of the other namespace: %v", err)
	}

	if !otherList.IsEmpty() {
		t.Fatalf("list of the other namespace = %v, want no rule", otherList.Strings())
	}
}

// testIPAllowlistLongestList checks that the store keeps a list of
// ipallow.MaxEntries IPv6 entries in their longest form, which is over the
// limit of 1024 bytes of other settings and under ipallow.MaxListBytes.
func testIPAllowlistLongestList(t *testing.T, s IPAllowlistFixture) {
	t.Helper()

	items := make([]string, 0, ipallow.MaxEntries)
	for i := range ipallow.MaxEntries {
		items = append(items, fmt.Sprintf("ffff:ffff:ffff:ffff:ffff:ffff:ffff:%04x/128", 0x1000+i))
	}

	ns := newNamespace(t, s, "acme")
	want := mustSetIPAllowlist(t, s, ns, items, ipAllowlistEntry(ns.Name))

	if size := len(want.Encode()); size <= 1024 || size > ipallow.MaxListBytes {
		t.Fatalf("the longest list holds %d bytes, want more than 1024 and at most %d", size, ipallow.MaxListBytes)
	}

	got, err := s.NamespaceList(t.Context(), ns.Name)
	if err != nil {
		t.Fatalf("get list: %v", err)
	}

	if got.Encode() != want.Encode() {
		t.Fatalf("list = %d bytes, want the %d bytes of the stored list", len(got.Encode()), len(want.Encode()))
	}
}

// testIPAllowlistNoBreakGlassCount checks that a write of the list of a
// namespace does not count network reach: with one working break-glass
// account, below the floor of working accounts, a list that holds no address
// of that account is stored, and the count of working accounts stays.
func testIPAllowlistNoBreakGlassCount(t *testing.T, s IPAllowlistFixture) {
	t.Helper()

	seeder, ok := any(s.IPAllowlistStore).(breakGlassSeeder)
	if !ok {
		t.Fatal("the store does not store break-glass accounts")
	}

	counter, ok := any(s.IPAllowlistStore).(principal.WorkingBreakGlassCounter)
	if !ok {
		t.Fatal("the store does not count working break-glass accounts")
	}

	seedWorkingBreakGlass(t, seeder, "prn-bg-1")

	before := workingCount(t, counter)
	if before >= principal.FloorWorkingPaths {
		t.Fatalf("working accounts = %d, want fewer than the floor %d", before, principal.FloorWorkingPaths)
	}

	ns := newNamespace(t, s, "acme")
	want := mustSetIPAllowlist(t, s, ns, []string{"203.0.113.0/24"}, ipAllowlistEntry(ns.Name))

	got, err := s.NamespaceList(t.Context(), ns.Name)
	if err != nil || got.Encode() != want.Encode() {
		t.Fatalf("list = %q, %v; want %q", got.Encode(), err, want.Encode())
	}

	if after := workingCount(t, counter); after != before {
		t.Fatalf("working accounts after the list write = %d, want %d", after, before)
	}
}

// testIPAllowlistReplace checks a second set replaces the first list.
func testIPAllowlistReplace(t *testing.T, s IPAllowlistFixture) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	mustSetIPAllowlist(t, s, ns, []string{"10.0.0.0/8"}, ipAllowlistEntry(ns.Name))
	want := mustSetIPAllowlist(t, s, ns, []string{"192.0.2.0/24"}, ipAllowlistEntry(ns.Name))

	got, err := s.NamespaceList(t.Context(), ns.Name)
	if err != nil {
		t.Fatalf("get list: %v", err)
	}

	if got.Encode() != want.Encode() {
		t.Fatalf("list = %q, want %q", got.Encode(), want.Encode())
	}
}

// testIPAllowlistZeroRemoves checks the zero List removes the rule.
func testIPAllowlistZeroRemoves(t *testing.T, s IPAllowlistFixture) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	mustSetIPAllowlist(t, s, ns, []string{"10.0.0.0/8"}, ipAllowlistEntry(ns.Name))

	entry := ipAllowlistEntry(ns.Name)

	err := SetIPAllowlist(t.Context(), s.Settings, IPAllowlistChange{
		Namespace: ns.Name, List: ipallow.List{}, Fence: ns.Fence(), Entry: entry,
	})
	if err != nil {
		t.Fatalf("remove the rule: %v", err)
	}

	got, err := s.NamespaceList(t.Context(), ns.Name)
	if err != nil {
		t.Fatalf("get list: %v", err)
	}

	if !got.IsEmpty() {
		t.Fatalf("list after a remove = %v, want no rule", got.Strings())
	}
}

// testIPAllowlistNamespacesWithListEmpty checks a store with no list answers
// an empty result.
func testIPAllowlistNamespacesWithListEmpty(t *testing.T, s IPAllowlistFixture) {
	t.Helper()

	newNamespace(t, s, "acme")

	got, err := s.NamespacesWithList(t.Context())
	if err != nil {
		t.Fatalf("list namespaces with a list: %v", err)
	}

	if got == nil || len(got) != 0 {
		t.Fatalf("namespaces with a list = %v, want an empty slice", got)
	}
}

// testIPAllowlistNamespacesWithListOrder checks the result holds only the
// namespaces with a list, in name order.
func testIPAllowlistNamespacesWithListOrder(t *testing.T, s IPAllowlistFixture) {
	t.Helper()

	beta := newNamespace(t, s, "beta")
	newNamespace(t, s, "gamma")
	acme := newNamespace(t, s, "acme")

	mustSetIPAllowlist(t, s, beta, []string{"10.0.0.0/8"}, ipAllowlistEntry(beta.Name))
	mustSetIPAllowlist(t, s, acme, []string{"192.0.2.0/24"}, ipAllowlistEntry(acme.Name))

	got, err := s.NamespacesWithList(t.Context())
	if err != nil {
		t.Fatalf("list namespaces with a list: %v", err)
	}

	want := []namespace.Name{"acme", "beta"}
	if names := namedListNames(got); !slices.Equal(names, want) {
		t.Fatalf("namespaces with a list = %v, want %v", names, want)
	}
}

// testIPAllowlistNamespacesWithListRemoved checks a namespace that lost its
// list is not in the result.
func testIPAllowlistNamespacesWithListRemoved(t *testing.T, s IPAllowlistFixture) {
	t.Helper()

	acme := newNamespace(t, s, "acme")
	mustSetIPAllowlist(t, s, acme, []string{"10.0.0.0/8"}, ipAllowlistEntry(acme.Name))

	err := SetIPAllowlist(t.Context(), s.Settings, IPAllowlistChange{
		Namespace: acme.Name, List: ipallow.List{}, Fence: acme.Fence(), Entry: ipAllowlistEntry(acme.Name),
	})
	if err != nil {
		t.Fatalf("remove the rule: %v", err)
	}

	got, err := s.NamespacesWithList(t.Context())
	if err != nil {
		t.Fatalf("list namespaces with a list: %v", err)
	}

	if len(got) != 0 {
		t.Fatalf("namespaces with a list = %v, want none", got)
	}
}

// testIPAllowlistNamespacesWithListSkipsEmpty checks a namespace whose name
// sorts first and whose list is empty is not in the result.
func testIPAllowlistNamespacesWithListSkipsEmpty(t *testing.T, s IPAllowlistFixture) {
	t.Helper()

	first := newNamespace(t, s, "aardvark")
	err := SetIPAllowlist(t.Context(), s.Settings, IPAllowlistChange{
		Namespace: first.Name, List: ipallow.List{}, Fence: first.Fence(), Entry: ipAllowlistEntry(first.Name),
	})
	if err != nil {
		t.Fatalf("set the empty list: %v", err)
	}

	beta := newNamespace(t, s, "beta")
	mustSetIPAllowlist(t, s, beta, []string{"10.0.0.0/8"}, ipAllowlistEntry(beta.Name))

	got, err := s.NamespacesWithList(t.Context())
	if err != nil {
		t.Fatalf("list namespaces with a list: %v", err)
	}

	want := []namespace.Name{"beta"}
	if names := namedListNames(got); !slices.Equal(names, want) {
		t.Fatalf("namespaces with a list = %v, want %v", names, want)
	}
}

// namedListNames returns the namespace names of lists, in their order.
func namedListNames(lists []ipallow.NamedList) []namespace.Name {
	out := make([]namespace.Name, 0, len(lists))
	for i := range lists {
		out = append(out, lists[i].Namespace)
	}

	return out
}

// testIPAllowlistNamespacesWithListCarriesList checks that each namespace in
// the result comes with the list that was set for it, IPv4 and IPv6 entries
// included, and never with the list of another namespace.
func testIPAllowlistNamespacesWithListCarriesList(t *testing.T, s IPAllowlistFixture) {
	t.Helper()

	acme := newNamespace(t, s, "acme")
	beta := newNamespace(t, s, "beta")

	wantAcme := mustSetIPAllowlist(t, s, acme, []string{"10.0.0.0/8", "2001:db8::/32"}, ipAllowlistEntry(acme.Name))
	wantBeta := mustSetIPAllowlist(t, s, beta, []string{"192.0.2.0/24"}, ipAllowlistEntry(beta.Name))

	got, err := s.NamespacesWithList(t.Context())
	if err != nil {
		t.Fatalf("list namespaces with a list: %v", err)
	}

	if len(got) != 2 {
		t.Fatalf("namespaces with a list = %v, want acme and beta", namedListNames(got))
	}

	want := []ipallow.NamedList{{Namespace: acme.Name, List: wantAcme}, {Namespace: beta.Name, List: wantBeta}}
	for i := range want {
		if got[i].Namespace != want[i].Namespace || got[i].List.Encode() != want[i].List.Encode() {
			t.Fatalf("namespace %d = %s with %q, want %s with %q",
				i, got[i].Namespace, got[i].List.Encode(), want[i].Namespace, want[i].List.Encode())
		}
	}
}

// testIPAllowlistNamespacesWithListReplaced checks that the result carries
// the current list of a namespace after a replace, not the first one.
func testIPAllowlistNamespacesWithListReplaced(t *testing.T, s IPAllowlistFixture) {
	t.Helper()

	acme := newNamespace(t, s, "acme")
	mustSetIPAllowlist(t, s, acme, []string{"10.0.0.0/8"}, ipAllowlistEntry(acme.Name))
	want := mustSetIPAllowlist(t, s, acme, []string{"198.51.100.0/24"}, ipAllowlistEntry(acme.Name))

	got, err := s.NamespacesWithList(t.Context())
	if err != nil {
		t.Fatalf("list namespaces with a list: %v", err)
	}

	if len(got) != 1 || got[0].Namespace != acme.Name || got[0].List.Encode() != want.Encode() {
		t.Fatalf("namespaces with a list = %+v, want acme with %q", got, want.Encode())
	}
}

// setManyLists makes n namespaces that each have a list.
func setManyLists(t *testing.T, s IPAllowlistFixture, n int) {
	t.Helper()

	for i := range n {
		ns := newNamespace(t, s, fmt.Sprintf("ns-%04d", i))
		mustSetIPAllowlist(t, s, ns, []string{"10.0.0.0/8"}, ipAllowlistEntry(ns.Name))
	}
}

// testIPAllowlistNamespacesWithListAtLimit checks that a store with exactly
// ipallow.MaxNamespacesWithList lists returns each name, in name order.
func testIPAllowlistNamespacesWithListAtLimit(t *testing.T, s IPAllowlistFixture) {
	t.Helper()

	setManyLists(t, s, ipallow.MaxNamespacesWithList)

	got, err := s.NamespacesWithList(t.Context())
	if err != nil {
		t.Fatalf("list namespaces with a list at the limit: %v", err)
	}

	names := namedListNames(got)
	if len(names) != ipallow.MaxNamespacesWithList || !slices.IsSorted(names) {
		t.Fatalf("namespaces with a list = %d names (sorted: %t), want %d in name order",
			len(names), slices.IsSorted(names), ipallow.MaxNamespacesWithList)
	}
}

// testIPAllowlistNamespacesWithListPastLimit checks that one list past
// ipallow.MaxNamespacesWithList gives ErrTooManyLists and no names.
func testIPAllowlistNamespacesWithListPastLimit(t *testing.T, s IPAllowlistFixture) {
	t.Helper()

	setManyLists(t, s, ipallow.MaxNamespacesWithList+1)

	got, err := s.NamespacesWithList(t.Context())
	if !errors.Is(err, ipallow.ErrTooManyLists) {
		t.Fatalf("list namespaces with a list past the limit: err = %v, want ErrTooManyLists", err)
	}

	if got != nil {
		t.Fatalf("namespaces with a list past the limit = %d names, want none", len(got))
	}
}

// testIPAllowlistUnknownNamespace checks both methods report ErrNotFound for
// an unknown namespace.
func testIPAllowlistUnknownNamespace(t *testing.T, s IPAllowlistFixture) {
	t.Helper()

	if _, err := s.NamespaceList(t.Context(), "ghost"); !errors.Is(err, namespace.ErrNotFound) {
		t.Fatalf("get the list of an unknown namespace: err = %v, want ErrNotFound", err)
	}

	ghost := namespace.Fence{Namespace: "ghost", FailoverVersion: 1}

	err := SetIPAllowlist(t.Context(), s.Settings, IPAllowlistChange{
		Namespace: "ghost", List: ipallow.List{}, Fence: ghost, Entry: ipAllowlistEntry("ghost"),
	})
	if !errors.Is(err, namespace.ErrNotFound) {
		t.Fatalf("set the list of an unknown namespace: err = %v, want ErrNotFound", err)
	}
}

// testIPAllowlistStaleFence checks a write with a stale fence is refused, and
// that the list is unchanged and no audit entry is appended.
func testIPAllowlistStaleFence(t *testing.T, s IPAllowlistFixture) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	mustSetIPAllowlist(t, s, ns, []string{"10.0.0.0/8"}, ipAllowlistEntry(ns.Name))
	before := auditTotal(t, s, ns.Name)

	stale := namespace.Fence{Namespace: ns.Name, FailoverVersion: ns.FailoverVersion + 1}
	next, err := ipallow.ParseList([]string{"192.0.2.0/24"})
	if err != nil {
		t.Fatalf("parse list: %v", err)
	}

	setErr := SetIPAllowlist(t.Context(), s.Settings, IPAllowlistChange{
		Namespace: ns.Name, List: next, Fence: stale, Entry: ipAllowlistEntry(ns.Name),
	})
	if !errors.Is(setErr, namespace.ErrFenced) {
		t.Fatalf("set with a stale fence: err = %v, want ErrFenced", setErr)
	}

	got, err := s.NamespaceList(t.Context(), ns.Name)
	if err != nil {
		t.Fatalf("get list: %v", err)
	}

	if got.Encode() != "10.0.0.0/8" {
		t.Fatalf("list after a refused write = %q, want the stored list", got.Encode())
	}

	if total := auditTotal(t, s, ns.Name); total != before {
		t.Fatalf("audit entries after a refused write = %d, want %d", total, before)
	}
}

// testIPAllowlistAuditEntry checks the entry of a list change appears in the
// chain of the namespace with the action and the stamped time.
func testIPAllowlistAuditEntry(t *testing.T, s IPAllowlistFixture) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	want := ipAllowlistEntry(ns.Name)
	mustSetIPAllowlist(t, s, ns, []string{"10.0.0.0/8"}, want)

	listing, err := s.List(t.Context(), ns.Name, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit entries: %v", err)
	}

	if len(listing.Entries) != 1 {
		t.Fatalf("audit entries = %+v, want the entry of the change", listing.Entries)
	}

	got := listing.Entries[0]
	if got.Kind != audit.KindChange || got.Object != want.Object || got.Action != want.Action ||
		!got.At.Equal(want.At) || got.Sequence != 1 {
		t.Fatalf("audit entry = %+v, want %+v as sequence 1", got, want)
	}
}

// testIPAllowlistInvalidEntry checks an entry that fails validation and an
// entry of another namespace each fail with audit.ErrInvalidEntry, and the
// list is unchanged.
func testIPAllowlistInvalidEntry(t *testing.T, s IPAllowlistFixture) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	mustSetIPAllowlist(t, s, ns, []string{"10.0.0.0/8"}, ipAllowlistEntry(ns.Name))

	invalid := ipAllowlistEntry(ns.Name)
	invalid.Subject = ""

	elsewhere := ipAllowlistEntry("other")

	next, parseErr := ipallow.ParseList([]string{"192.0.2.0/24"})
	if parseErr != nil {
		t.Fatalf("parse list: %v", parseErr)
	}

	refused := []audit.Entry{invalid, elsewhere}
	for i := range refused {
		e := &refused[i]

		err := SetIPAllowlist(t.Context(), s.Settings, IPAllowlistChange{
			Namespace: ns.Name, List: next, Fence: ns.Fence(), Entry: *e,
		})
		if !errors.Is(err, audit.ErrInvalidEntry) {
			t.Fatalf("set with entry %+v: err = %v, want ErrInvalidEntry", e, err)
		}
	}

	got, err := s.NamespaceList(t.Context(), ns.Name)
	if err != nil {
		t.Fatalf("get list: %v", err)
	}

	if got.Encode() != "10.0.0.0/8" {
		t.Fatalf("list after a refused write = %q, want the stored list", got.Encode())
	}
}

// testIPAllowlistBackupRoundTrip exports a store whose namespace holds a
// list, checks the settings file carries it, and stages and applies the
// export into a fresh store: the restored store holds the same list.
func testIPAllowlistBackupRoundTrip(t *testing.T, newStore IPAllowlistFactory) {
	t.Helper()

	src := newStore(t)
	ns := newNamespace(t, src, "acme")
	want := mustSetIPAllowlist(t, src, ns, []string{"10.0.0.0/8", "2001:db8::/32"}, ipAllowlistEntry(ns.Name))

	sink, sum, files := exportPortable(t, ipAllowlistPortable(t, src))

	settings := readPortableLines(
		t,
		backup.PortablePath("settings"),
		sink.files[backup.PortablePath("settings")].Bytes(),
	)
	row := findPortableRow(t, settings, "key", ipallow.SettingNamespace)

	raw, isText := row["value"].(string)
	if !isText || raw != want.Encode() || row["scope_id"] != ns.ID.String() {
		t.Fatalf("settings row = %v, want %q in the scope of the namespace", row, want.Encode())
	}

	dst := newStore(t)
	staged := ipAllowlistPortable(t, dst)

	_, stageErr := staged.StagePortable(t.Context(), sink.read, backup.WantOf(sum), files, StageAs(t, staged))
	if stageErr != nil {
		t.Fatalf("stage portable backup: %v", stageErr)
	}

	if err := staged.ApplyStaging(t.Context()); err != nil {
		t.Fatalf("apply staged backup: %v", err)
	}

	got, err := dst.NamespaceList(t.Context(), ns.Name)
	if err != nil {
		t.Fatalf("get the restored list: %v", err)
	}

	if got.Encode() != want.Encode() {
		t.Fatalf("restored list = %q, want %q", got.Encode(), want.Encode())
	}
}

// ipAllowlistPortable returns s as a portable restore store for the backup
// round trip, which uses the shared export helpers.
func ipAllowlistPortable( //nolint:ireturn // The shared export helpers take the interface.
	t *testing.T, s IPAllowlistFixture,
) PortableRestoreStore {
	t.Helper()

	ps, ok := any(s.IPAllowlistStore).(PortableRestoreStore)
	if !ok {
		t.Fatal("the store does not export the portable format")
	}

	return ps
}
