// Package registrytest is the conformance suite of the ports of package
// registry. A new Store adapter runs RunStore with a StoreFactory. A new
// SignatureVerifier adapter runs RunVerifier with a VerifierFactory.
//
// The cases for Store are complete and run on the memory reference in this
// package's tests. The cases for SignatureVerifier are a skeleton: they skip
// until an adapter and a key fixture exist.
package registrytest

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// The namespaces of the fixtures.
const (
	acme namespace.Name = "acme"
	beta namespace.Name = "beta"
)

const (
	protocolV5  = "5.0"
	protocolV6  = "6.0"
	publisher   = "user-1"
	v100        = "1.0.0"
	archiveSize = 10
	sumA        = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	sumB        = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	sumC        = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	sumD        = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	fingerprint = "ABABABABABABABABABABABABABABABABABABABAB"
	// actionPublish is the action of the audit entry of a publish.
	actionPublish = "registry:publish"
	// fixtureT is the epoch of the fixtures, in Unix milliseconds.
	fixtureT = 1_800_000_000_000
	// addressModule is the name of the module of the address cases. It is also
	// the name of one provider, so a page of providers never holds it.
	addressModule = "payments"
	// addressSystem is the target system of the module of the address cases.
	addressSystem = "aws"
	// addressPageSize is the page size that the address case reads with.
	addressPageSize = 2
)

// Harness is one fresh, empty store for one subtest. Namespace makes the
// namespace name and returns its current fence. Entries returns the audit
// entries that the store wrote for the namespace, oldest first. The entries
// of the key store are in it too: the suite counts only the publish entries.
type Harness struct {
	Store registry.Store
	// Keys is the key store of the same database. The suite registers the
	// signing key of a release in it before the publish, because the store
	// checks the key in the transaction of the publish.
	Keys      registry.KeyStore
	Namespace func(t *testing.T, name namespace.Name) namespace.Fence
	Entries   func(t *testing.T, name namespace.Name) []audit.Entry

	// The fields below serve RunBlobHolds only. The other suites do not read
	// them, so they can be nil there.

	// ID returns the ID of the namespace.
	ID func(t *testing.T, name namespace.Name) namespace.ID
	// Operations is the durable store of the same database.
	Operations durable.Store
	// ExpireHolds ends each hold, as if its time passed.
	ExpireHolds func(t *testing.T)
	// ExpireClaims ends the lease of each claim, as if its time passed.
	ExpireClaims func(t *testing.T)
	// DamageReleases writes a text that does not decode in front of the
	// archives of each release row, so that the row still holds its hashes. It
	// is nil for a store that holds no text.
	DamageReleases func(t *testing.T)
	// DamageCursor writes a text that is no key as the place of the walk.
	DamageCursor func(t *testing.T)
	// Maintenance puts the installation in maintenance mode. It is nil for a
	// store that has no installation state.
	Maintenance func(t *testing.T)
	// HoldRows returns the stored holds of the namespace, also a hold that
	// ended.
	HoldRows func(t *testing.T, name namespace.Name) []holdRow
	// KeepStoredFiles empties each column of the release rows that can name a
	// file, but not the stored files. It is nil for a store with no columns.
	KeepStoredFiles func(t *testing.T)
	// RefuseEntries makes each later append of an audit entry fail. It is nil
	// for a store whose append cannot fail.
	RefuseEntries func(t *testing.T)
	// WhileLocked locks the row of the namespace in a transaction of its own and
	// starts call. When call waits for the lock, it stores the hold add, or ends
	// each hold when add is nil, and commits. It returns the answer of call. It is
	// nil for a store with no row lock.
	WhileLocked func(t *testing.T, name namespace.Name, add *holdRow, call func() error) error
}

// holdRow is one stored hold. Left is the time to its end, on the clock of the
// database. Delete is true for the hold of a delete.
type holdRow = struct {
	Hash   string
	Holder string
	Left   time.Duration
	Delete bool
}

// StoreFactory returns a fresh harness for one subtest.
type StoreFactory func(t *testing.T) Harness

type storeCase struct {
	name string
	test func(t *testing.T, h Harness)
}

// RunStore runs every case of the Store suite.
func RunStore(t *testing.T, newHarness StoreFactory) {
	t.Helper()

	for _, tc := range storeCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newHarness(t))
		})
	}
}

// provider returns a valid provider release of the namespace acme.
func provider(name, version string) registry.Release {
	return registry.Release{
		State:           registry.Published,
		Address:         address(acme, registry.KindProvider, name, ""),
		Version:         version,
		SumsFile:        "terraform-provider-" + name + "_" + version + "_SHA256SUMS",
		SumsSHA256:      sumA,
		SignatureFile:   "terraform-provider-" + name + "_" + version + "_SHA256SUMS.sig",
		SignatureSHA256: sumB,
		KeyFingerprint:  fingerprint,
		Protocols:       []string{protocolV5},
		PublishedBy:     publisher,
		PublishedAt:     time.UnixMilli(fixtureT).UTC(),
		Archives: []registry.Archive{{
			Platform: "linux_amd64",
			FileName: "terraform-provider-" + name + "_" + version + "_linux_amd64.zip",
			SHA256:   sumA,
			Size:     archiveSize,
			H1:       "", // Fixture that no install reads.
		}},
		Files: nil,
	}
}

// address returns an address of namespace ns.
func address(ns namespace.Name, kind registry.Kind, name, system string) registry.Address {
	return registry.Address{Namespace: ns, Kind: kind, Name: name, System: system}
}

// stale returns a fence that does not match the one the store holds.
func stale(f namespace.Fence) namespace.Fence {
	return namespace.Fence{Namespace: f.Namespace, FailoverVersion: f.FailoverVersion + 1}
}

// entry returns the audit entry of a publish into ns. It passes the checks of
// a real audit store: an object, a channel, a kind and an outcome.
func entry(ns namespace.Name) audit.Entry {
	return audit.Entry{
		At:            time.UnixMilli(fixtureT).UTC(),
		Namespace:     ns,
		Subject:       "user:ada",
		Action:        actionPublish,
		IDPSubject:    "",
		TokenID:       "",
		Object:        ns.String(),
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "192.0.2.1",
		UserAgent:     "",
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

// homed makes the namespace name and registers the signing key of the fixture
// releases in it. It returns the fence of the namespace.
func homed(t *testing.T, h Harness, name namespace.Name) namespace.Fence {
	t.Helper()

	f := h.Namespace(t, name)

	rec := keyRecord(name, keyOne)
	rec.Key.Fingerprint = fingerprint

	if err := h.Keys.AddKey(t.Context(), rec, f, keyEntry(name)); err != nil {
		t.Fatalf("AddKey(%s): %v", fingerprint, err)
	}

	return f
}

// publishEntries returns the audit entries of the publishes in acme.
func publishEntries(t *testing.T, h Harness) []audit.Entry {
	t.Helper()

	var out []audit.Entry

	all := h.Entries(t, acme)

	for i := range all {
		if all[i].Action == actionPublish {
			out = append(out, all[i])
		}
	}

	return out
}

func storeCases() []storeCase {
	return []storeCase{
		{"publish then get", testPublishGet},
		{"lifecycle", testLifecycle},
		{"provider file flags", testProviderFlags},
		{"get of a missing version", testGetMissing},
		{"get with a bad version", testGetBadVersion},
		{"publish of an invalid release", testPublishInvalid},
		{"publish with an H1 of another form", testPublishBadH1},
		{"publish with a stale fence", testPublishStale},
		{"publish with the fence of another namespace", testPublishOtherFence},
		{"repeat with the same content", testPublishRepeat},
		{"conflict with other hashes", testPublishConflict},
		{"namespaces do not share an address", testIsolation},
		{"a provider and a module of one name are two addresses", testKinds},
		{"a plugin is a kind of its own", testPlugin},
		{"a plugin release with a provider archive name is refused", testPluginInvalid},
		{"concurrent publishes of one version, other content", testPublishConcurrent},
		{"concurrent publishes of one version, other H1", testPublishConcurrentH1},
		{"concurrent publishes of one version, same content", testPublishConcurrentSame},
		{"a publish writes one audit entry", testAuditOnPublish},
		{"a refused publish writes no audit entry", testAuditOnRefusal},
		{"an identical repeat writes no audit entry", testAuditOnRepeat},
		{"get returns a copy", testGetCopy},
		{"a signature is kept and counts as content", testSignature},
		{"the plugin protocols are kept and count as content", testProtocols},
		{"a provider with bad plugin protocols is refused", testBadProtocols},
		{"an unsigned provider is refused", testUnsignedProvider},
		{"list orders by semantic version precedence", testListOrder},
		{"addresses are read in pages", testAddresses},
		{"module addresses are read in pages", testModuleAddresses},
		{"namespaces of a plugin are read in pages", testPluginNamespaces},
		{"namespaces of a plugin with a bad argument", testPluginNamespacesInvalid},
		{"addresses with a bad cursor", testAddressesBadCursor},
		{"addresses with a bad limit", testAddressesBadLimit},
		{"addresses with a bad kind", testAddressesBadKind},
		{"publish with a key that the namespace removed", testPublishRemovedKey},
		{"publish with a key that the namespace never trusted", testPublishUnknownKey},
	}
}

// RunProviderFlagPersistence checks two registry adapters on one database, then
// opens the database again after the subtest closes both handles.
func RunProviderFlagPersistence(t *testing.T, open func(*testing.T) (Harness, registry.Store)) {
	t.Helper()
	rel := provider("payments", v100)
	twin := rel
	twin.Address.Namespace = beta
	if !t.Run("two adapters", func(t *testing.T) {
		writer, reader := open(t)
		f := homed(t, writer, acme)
		mustPublish(t, writer, rel, f)
		mustPublish(t, writer, twin, homed(t, writer, beta))
		checkProviderIndex(t, reader, rel.Address, v100)
		err := writer.Store.FlagProviderFile(t.Context(), fileRef(rel.Address, sumB), f, flagEntry(acme, sumB))
		if err != nil {
			t.Fatal(err)
		}
		checkProviderIndex(t, reader, rel.Address)
		checkProviderIndex(t, reader, twin.Address, v100)
	}) {
		return
	}
	reopened, _ := open(t)
	checkProviderIndex(t, reopened.Store, rel.Address)
	checkProviderIndex(t, reopened.Store, twin.Address, v100)
}

// fileRef returns the reference of the file sum of version v100 of addr.
func fileRef(addr registry.Address, sum string) registry.FileRef {
	return registry.FileRef{Address: addr, Version: v100, SHA256: sum}
}

// flagEntry returns the audit entry of a file flag in ns.
func flagEntry(ns namespace.Name, sum string) audit.Entry {
	e := entry(ns)
	e.Subject = "registry-integrity-check"
	e.Action = actionFlag
	e.Object = "provider/payments@" + v100
	e.Version = v100
	e.SourceIP = ""
	e.Reason = "digest mismatch"
	e.Changes = []audit.Change{{Key: "registry.corruptFile", Old: nil, New: sum, Layer: "", TakesEffect: ""}}
	return e
}

// actionFlag is the action of the audit entry of a file flag in the suite.
const actionFlag = "registry:read"

func testProviderFlags(t *testing.T, h Harness) {
	t.Helper()
	ctx := t.Context()
	f, other := homed(t, h, acme), homed(t, h, beta)
	rel := provider("payments", v100)
	mustPublish(t, h, rel, f)
	twin := rel
	twin.Address.Namespace = beta
	mustPublish(t, h, twin, other)
	mustPublish(t, h, provider("payments", "2.0.0"), f)
	checkFlags(t, h.Store, rel.Address, v100)
	checkRefusedFlags(t, h, rel.Address, f, other)
	checkFlags(t, h.Store, rel.Address, v100)
	checkProviderIndex(t, h.Store, rel.Address, v100, "2.0.0")
	if n := countFlagEntries(t, h, acme); n != 0 {
		t.Fatalf("refused flags wrote %d entries", n)
	}
	for _, sum := range []string{sumB, sumA, sumB} {
		if err := h.Store.FlagProviderFile(ctx, fileRef(rel.Address, sum), f, flagEntry(acme, sum)); err != nil {
			t.Fatal(err)
		}
	}
	checkFlags(t, h.Store, rel.Address, v100, sumA, sumB)
	checkFlags(t, h.Store, rel.Address, "2.0.0")
	checkFlags(t, h.Store, twin.Address, v100)
	// One entry for each new flag: the repeat of sumB changes nothing.
	const newFlags = 2
	if n := countFlagEntries(t, h, acme); n != newFlags {
		t.Fatalf("flag entries: got %d, want %d", n, newFlags)
	}
	if n := countFlagEntries(t, h, beta); n != 0 {
		t.Fatalf("flag entries of another namespace: got %d, want 0", n)
	}
	checkProviderIndex(t, h.Store, rel.Address, "2.0.0")
	checkProviderIndex(t, h.Store, twin.Address, v100)
	if all, err := h.Store.List(ctx, rel.Address); err != nil || len(all) != 2 || all[0].State != registry.Published {
		t.Fatalf("release history changed: %v, %v", all, err)
	}
	checkFlagReads(t, h, rel.Address)
}

// checkRefusedFlags sends each flag that the store must refuse.
func checkRefusedFlags(t *testing.T, h Harness, addr registry.Address, f, other namespace.Fence) {
	t.Helper()
	noEntry := flagEntry(acme, sumA)
	noEntry.Subject = ""
	module := addr
	module.Kind = registry.KindModule
	module.System = "aws"
	ref := func(a registry.Address, version, sum string) registry.FileRef {
		return registry.FileRef{Address: a, Version: version, SHA256: sum}
	}
	cases := []struct {
		name  string
		ref   registry.FileRef
		fence namespace.Fence
		e     audit.Entry
		want  error
	}{
		{"fence of another namespace", ref(addr, v100, sumA), other, flagEntry(acme, sumA), namespace.ErrFenced},
		{"stale fence", ref(addr, v100, sumA), stale(f), flagEntry(acme, sumA), namespace.ErrFenced},
		{"file of no release", ref(addr, v100, sumC), f, flagEntry(acme, sumC), registry.ErrNotFound},
		{"missing version", ref(addr, "3.0.0", sumA), f, flagEntry(acme, sumA), registry.ErrNotFound},
		{"bad version", ref(addr, "bad", sumA), f, flagEntry(acme, sumA), registry.ErrInvalid},
		{"module address", ref(module, v100, sumA), f, flagEntry(acme, sumA), registry.ErrInvalid},
		{"entry of another namespace", ref(addr, v100, sumA), f, flagEntry(beta, sumA), audit.ErrInvalidEntry},
		{"entry that is not valid", ref(addr, v100, sumA), f, noEntry, audit.ErrInvalidEntry},
		// Hostile digests: JSON path syntax, quotes and a key of another
		// member. The store refuses each one before any SQL runs.
		{"digest with a dot", ref(addr, v100, "a.b"), f, flagEntry(acme, sumA), registry.ErrInvalid},
		{"digest with a quote", ref(addr, v100, `a"b`), f, flagEntry(acme, sumA), registry.ErrInvalid},
		{"digest as a path", ref(addr, v100, "$."+sumA), f, flagEntry(acme, sumA), registry.ErrInvalid},
		{"digest with a member", ref(addr, v100, sumA+`"."x`), f, flagEntry(acme, sumA), registry.ErrInvalid},
		{"uppercase digest", ref(addr, v100, strings.ToUpper(sumA)), f, flagEntry(acme, sumA), registry.ErrInvalid},
		{"empty digest", ref(addr, v100, ""), f, flagEntry(acme, sumA), registry.ErrInvalid},
	}
	for i := range cases {
		tc := &cases[i]
		if err := h.Store.FlagProviderFile(t.Context(), tc.ref, tc.fence, tc.e); !errors.Is(err, tc.want) {
			t.Fatalf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}
}

// checkFlagReads checks the errors of ProviderFileFlags.
func checkFlagReads(t *testing.T, h Harness, addr registry.Address) {
	t.Helper()
	module := addr
	module.Kind = registry.KindModule
	module.System = "aws"
	for _, tc := range []struct {
		addr    registry.Address
		version string
		want    error
	}{
		{addr, "3.0.0", registry.ErrNotFound},
		{addr, "bad", registry.ErrInvalid},
		{module, v100, registry.ErrInvalid},
	} {
		if _, err := h.Store.ProviderFileFlags(t.Context(), tc.addr, tc.version); !errors.Is(err, tc.want) {
			t.Fatalf("flags of %v@%s: got %v, want %v", tc.addr, tc.version, err, tc.want)
		}
	}
}

// checkFlags checks the file flags of the release of addr at version.
func checkFlags(t *testing.T, store registry.Store, addr registry.Address, version string, want ...string) {
	t.Helper()
	got, err := store.ProviderFileFlags(t.Context(), addr, version)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !slices.Equal(got, want) {
		t.Fatalf("flags of %v@%s: got %v, want %v", addr, version, got, want)
	}
}

// countFlagEntries counts the audit entries of file flags in ns.
func countFlagEntries(t *testing.T, h Harness, ns namespace.Name) int {
	t.Helper()
	n := 0
	entries := h.Entries(t, ns)
	for i := range entries {
		if entries[i].Subject == "registry-integrity-check" {
			n++
		}
	}
	return n
}

func checkProviderIndex(t *testing.T, store registry.Store, addr registry.Address, want ...string) {
	t.Helper()
	rows, err := store.ListUnflagged(t.Context(), addr)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(rows))
	for i := range rows {
		got = append(got, rows[i].Version)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("versions for %v: got %v, want %v", addr, got, want)
	}
}

func testPublishGet(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)
	r := provider("payments", v100)
	mustPublish(t, h, r, f)

	got, err := h.Store.Get(t.Context(), r.Address, r.Version)
	if err != nil || !got.SameContent(r) || got.PublishedBy != r.PublishedBy {
		t.Fatalf("Get = %+v, %v", got, err)
	}
}

func testGetMissing(t *testing.T, h Harness) {
	t.Helper()

	homed(t, h, acme)

	_, err := h.Store.Get(t.Context(), address(acme, registry.KindProvider, "payments", ""), v100)
	if !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("Get = %v, want ErrNotFound", err)
	}
}

func testGetBadVersion(t *testing.T, h Harness) {
	t.Helper()

	homed(t, h, acme)

	_, err := h.Store.Get(t.Context(), address(acme, registry.KindProvider, "payments", ""), "../1")
	if !errors.Is(err, registry.ErrInvalid) {
		t.Fatalf("Get = %v, want ErrInvalid", err)
	}
}

func testPublishInvalid(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)
	r := provider("payments", v100)
	r.Archives[0].SHA256 = "nothex"

	err := PublishHeld(t.Context(), h.Store, r, f, entry(acme))
	if !errors.Is(err, registry.ErrInvalid) {
		t.Fatalf("Publish = %v, want ErrInvalid", err)
	}

	expectNoReleases(t, h, r.Address)
}

// testPublishBadH1 publishes archives with an H1 of another form. The store
// refuses each one with ErrInvalid and stores nothing.
func testPublishBadH1(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)

	for _, bad := range []string{
		"h1:not-a-digest",
		h1Of("tree") + "\n",
		"sha256:" + sumA,
		h1Of("tree")[:len(h1Of("tree"))-1],
	} {
		r := provider("payments", v100)
		r.Archives[0].H1 = bad

		err := PublishHeld(t.Context(), h.Store, r, f, entry(acme))
		if !errors.Is(err, registry.ErrInvalid) {
			t.Fatalf("Publish with H1 %q = %v, want ErrInvalid", bad, err)
		}
	}

	expectNoReleases(t, h, address(acme, registry.KindProvider, "payments", ""))
}

// h1Of returns an H1 digest in the stored form, made from seed.
func h1Of(seed string) string {
	sum := sha256.Sum256([]byte(seed))

	return "h1:" + base64.StdEncoding.EncodeToString(sum[:])
}

func testPublishStale(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)
	r := provider("payments", v100)

	err := PublishHeld(t.Context(), h.Store, r, stale(f), entry(acme))
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("Publish = %v, want ErrFenced", err)
	}

	expectNoReleases(t, h, r.Address)
}

func testPublishOtherFence(t *testing.T, h Harness) {
	t.Helper()

	homed(t, h, acme)
	other := homed(t, h, beta)
	r := provider("payments", v100)

	err := PublishHeld(t.Context(), h.Store, r, other, entry(acme))
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("Publish = %v, want ErrFenced", err)
	}

	expectNoReleases(t, h, r.Address)
}

func testPublishRepeat(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)
	r := provider("payments", v100)
	mustPublish(t, h, r, f)

	again := r
	again.PublishedBy = "user-2"
	again.PublishedAt = r.PublishedAt.Add(time.Hour)
	mustPublish(t, h, again, f)

	got, err := h.Store.Get(t.Context(), r.Address, r.Version)
	if err != nil || got.PublishedBy != publisher || !got.PublishedAt.Equal(r.PublishedAt) {
		t.Fatalf("the repeat changed the record: %+v, %v", got, err)
	}
}

func testPublishConflict(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)
	r := provider("payments", v100)
	mustPublish(t, h, r, f)

	other := provider("payments", v100)
	other.Archives[0].SHA256 = sumB

	err := PublishHeld(t.Context(), h.Store, other, f, entry(acme))
	if !errors.Is(err, registry.ErrVersionExists) {
		t.Fatalf("Publish = %v, want ErrVersionExists", err)
	}

	got, err := h.Store.Get(t.Context(), r.Address, r.Version)
	if err != nil || got.Archives[0].SHA256 != sumA {
		t.Fatalf("the conflict changed the record: %+v, %v", got, err)
	}

	// The same hashes with another H1 are other content: H1 counts in
	// SameContent, so the store refuses the republish in its transaction.
	changed := provider("payments", v100)
	changed.Archives[0].H1 = h1Of("other unpacked tree")

	publishErr := PublishHeld(t.Context(), h.Store, changed, f, entry(acme))
	if !errors.Is(publishErr, registry.ErrVersionExists) {
		t.Fatalf("Publish with another H1 = %v, want ErrVersionExists", publishErr)
	}

	again, err := h.Store.Get(t.Context(), r.Address, r.Version)
	if err != nil || again.Archives[0].H1 != "" {
		t.Fatalf("the H1 conflict changed the record: %+v, %v", again, err)
	}
}

func testIsolation(t *testing.T, h Harness) {
	t.Helper()

	fa := homed(t, h, acme)
	homed(t, h, beta)
	mustPublish(t, h, provider("payments", v100), fa)

	_, err := h.Store.Get(t.Context(), address(beta, registry.KindProvider, "payments", ""), v100)
	if !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("Get in another namespace = %v, want ErrNotFound", err)
	}
}

func testKinds(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)
	mustPublish(t, h, provider("vpc", v100), f)

	mod := registry.Release{
		State:           registry.Published,
		Address:         address(acme, registry.KindModule, "vpc", "aws"),
		Version:         v100,
		SumsFile:        "",
		SumsSHA256:      "",
		SignatureFile:   "",
		SignatureSHA256: "",
		KeyFingerprint:  "",
		Protocols:       nil,
		PublishedBy:     publisher,
		PublishedAt:     time.UnixMilli(fixtureT).UTC(),
		Archives: []registry.Archive{{
			Platform: "",
			FileName: "vpc.zip",
			SHA256:   sumB,
			Size:     1,
			H1:       "", // Fixture that no install reads.
		}},
		Files: nil,
	}
	mustPublish(t, h, mod, f)

	got, err := h.Store.Get(t.Context(), mod.Address, v100)
	if err != nil || got.Archives[0].SHA256 != sumB {
		t.Fatalf("Get module = %+v, %v", got, err)
	}
}

// plugin returns a valid plugin release of the namespace acme.
func plugin(name, version string) registry.Release {
	return registry.Release{
		State:           registry.Published,
		Address:         address(acme, registry.KindPlugin, name, ""),
		Version:         version,
		SumsFile:        registry.PluginSumsName(name, version),
		SumsSHA256:      sumA,
		SignatureFile:   registry.PluginSignatureName(name, version),
		SignatureSHA256: sumB,
		KeyFingerprint:  fingerprint,
		Protocols:       nil,
		PublishedBy:     publisher,
		PublishedAt:     time.UnixMilli(fixtureT).UTC(),
		Archives: []registry.Archive{{
			Platform: "linux_amd64",
			FileName: registry.PluginArchiveName(name, version, "linux_amd64"),
			SHA256:   sumC,
			Size:     archiveSize,
			H1:       "",
		}},
		Files: nil,
	}
}

// testPlugin checks that a plugin is a kind of its own: it is stored, read,
// listed and paged under its own address, and a provider of the same name is
// another address that never answers for it.
func testPlugin(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)
	rel := plugin("aws-extra", v100)
	mustPublish(t, h, rel, f)
	mustPublish(t, h, provider("aws-extra", v100), f)

	got, err := h.Store.Get(t.Context(), rel.Address, v100)
	if err != nil || !got.SameContent(rel) || got.Address.Kind != registry.KindPlugin {
		t.Fatalf("Get plugin = %+v, %v", got, err)
	}

	if got.Archives[0].SHA256 != sumC || got.Archives[0].H1 != "" || len(got.Protocols) != 0 {
		t.Fatalf("Get plugin archive = %+v, protocols %v", got.Archives, got.Protocols)
	}

	prov, err := h.Store.Get(t.Context(), address(acme, registry.KindProvider, "aws-extra", ""), v100)
	if err != nil || prov.Address.Kind != registry.KindProvider || prov.Archives[0].SHA256 != sumA {
		t.Fatalf("Get provider of the same name = %+v, %v", prov, err)
	}

	checkPluginLists(t, h, rel.Address)
}

// checkPluginLists checks that List and Addresses of the plugin at addr give
// the plugin only, and that another namespace does not hold it.
func checkPluginLists(t *testing.T, h Harness, addr registry.Address) {
	t.Helper()

	list, err := h.Store.List(t.Context(), addr)
	if err != nil || len(list) != 1 || list[0].Address.Kind != registry.KindPlugin {
		t.Fatalf("List plugin = %+v, %v", list, err)
	}

	page, _, err := h.Store.Addresses(t.Context(), acme, registry.KindPlugin, "", registry.MaxAddressPage)
	if err != nil || len(page) != 1 || page[0] != addr {
		t.Fatalf("Addresses plugin = %+v, %v", page, err)
	}

	_, err = h.Store.Get(t.Context(), address(beta, registry.KindPlugin, "aws-extra", ""), v100)
	if !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("Get plugin in another namespace = %v, want ErrNotFound", err)
	}
}

// testPluginInvalid checks that a plugin release with an archive name or
// protocols that the kind refuses is refused and stored nowhere.
func testPluginInvalid(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)

	bad := plugin("aws-extra", v100)
	bad.Archives[0].FileName = "terraform-provider-aws-extra_1.0.0_linux_amd64.zip"

	withProtocols := plugin("aws-extra", v100)
	withProtocols.Protocols = []string{protocolV5}

	refused := []registry.Release{bad, withProtocols}
	for i := range refused {
		if err := PublishHeld(t.Context(), h.Store, refused[i], f, entry(acme)); !errors.Is(err, registry.ErrInvalid) {
			t.Fatalf("Publish = %v, want ErrInvalid", err)
		}
	}

	expectNoReleases(t, h, address(acme, registry.KindPlugin, "aws-extra", ""))
}

func testListOrder(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)

	want := []string{"1.0.0-rc.1", v100, "1.2.0", "1.9.0", "1.10.0"}
	for _, v := range []string{"1.10.0", "1.2.0", v100, "1.9.0", "1.0.0-rc.1"} {
		mustPublish(t, h, provider("payments", v), f)
	}

	got, err := h.Store.List(t.Context(), address(acme, registry.KindProvider, "payments", ""))
	if err != nil || len(got) != len(want) {
		t.Fatalf("List = %+v, %v", got, err)
	}

	for i, v := range want {
		if got[i].Version != v {
			t.Fatalf("List[%d] = %s, want %s (semantic version precedence)", i, got[i].Version, v)
		}
	}
}

func testPublishConcurrent(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)
	hashes := []string{sumA, sumB, sumC, sumD}
	errs := make([]error, len(hashes))

	var wg sync.WaitGroup

	for i, sum := range hashes {
		r := provider("payments", v100)
		r.Archives[0].SHA256 = sum

		wg.Go(func() {
			errs[i] = PublishHeld(t.Context(), h.Store, r, f, entry(acme))
		})
	}

	wg.Wait()

	wins := 0

	for _, err := range errs {
		switch {
		case err == nil:
			wins++
		case !errors.Is(err, registry.ErrVersionExists):
			t.Fatalf("Publish = %v, want nil or ErrVersionExists", err)
		default:
		}
	}

	if wins != 1 {
		t.Fatalf("%d publishes won, want exactly 1", wins)
	}

	if n := len(publishEntries(t, h)); n != 1 {
		t.Fatalf("%d audit entries, want 1", n)
	}
}

// publishAtOnce publishes each release of rels at the same time with fence f
// and returns the error of each publish.
func publishAtOnce(t *testing.T, h Harness, f namespace.Fence, rels []registry.Release) []error {
	t.Helper()

	errs := make([]error, len(rels))

	var wg sync.WaitGroup

	for i := range rels {
		wg.Go(func() {
			errs[i] = PublishHeld(t.Context(), h.Store, rels[i], f, entry(acme))
		})
	}

	wg.Wait()

	return errs
}

// testPublishConcurrentH1 checks two publishes of one version at the same
// time whose archives have the same hashes and another H1. One stores its
// release, and the other gets ErrVersionExists.
func testPublishConcurrentH1(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)

	first := provider("payments", v100)
	first.Archives[0].H1 = h1Of("first unpacked tree")
	second := provider("payments", v100)
	second.Archives[0].H1 = h1Of("second unpacked tree")

	rels := []registry.Release{first, second}
	errs := publishAtOnce(t, h, f, rels)

	wins, want := 0, ""

	for i, err := range errs {
		switch {
		case err == nil:
			wins++
			want = rels[i].Archives[0].H1
		case !errors.Is(err, registry.ErrVersionExists):
			t.Fatalf("Publish = %v, want nil or ErrVersionExists", err)
		default:
		}
	}

	if wins != 1 {
		t.Fatalf("%d publishes with another H1 stored a release, want exactly 1", wins)
	}

	got, err := h.Store.Get(t.Context(), first.Address, v100)
	if err != nil || got.Archives[0].H1 != want {
		t.Fatalf("Get = %+v, %v, want the H1 %s of the publish that stored", got, err, want)
	}

	if n := len(publishEntries(t, h)); n != 1 {
		t.Fatalf("%d audit entries, want 1", n)
	}
}

// testPublishConcurrentSame checks two publishes of one version at the same
// time with the same content and the same H1. Both report success, and one
// release with one audit entry stays.
func testPublishConcurrentSame(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)

	r := provider("payments", v100)
	r.Archives[0].H1 = h1Of("same unpacked tree")

	for i, err := range publishAtOnce(t, h, f, []registry.Release{r, r}) {
		if err != nil {
			t.Fatalf("Publish %d of the same content = %v, want nil", i, err)
		}
	}

	got, err := h.Store.List(t.Context(), r.Address)
	if err != nil || len(got) != 1 || !got[0].SameContent(r) {
		t.Fatalf("List = %+v, %v, want the one release", got, err)
	}

	if n := len(publishEntries(t, h)); n != 1 {
		t.Fatalf("%d audit entries, want 1", n)
	}
}

func testAuditOnPublish(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)
	mustPublish(t, h, provider("payments", v100), f)

	got := publishEntries(t, h)
	if len(got) != 1 || got[0].Action != actionPublish || got[0].Namespace != acme {
		t.Fatalf("entries = %+v, want one registry:publish entry", got)
	}
}

func testAuditOnRefusal(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)
	mustPublish(t, h, provider("payments", v100), f)

	invalid := provider("ledger", v100)
	invalid.Archives[0].SHA256 = "nothex"

	conflict := provider("payments", v100)
	conflict.Archives[0].SHA256 = sumB

	refused := map[string]func() error{
		"invalid": func() error { return PublishHeld(t.Context(), h.Store, invalid, f, entry(acme)) },
		"stale": func() error {
			return PublishHeld(t.Context(), h.Store, provider("ledger", v100), stale(f), entry(acme))
		},
		"conflict": func() error { return PublishHeld(t.Context(), h.Store, conflict, f, entry(acme)) },
	}

	for name, publish := range refused {
		if err := publish(); err == nil {
			t.Fatalf("%s publish succeeded", name)
		}
	}

	if n := len(publishEntries(t, h)); n != 1 {
		t.Fatalf("%d audit entries after refusals, want 1", n)
	}
}

// testAuditOnRepeat holds the rule for an identical repeat: the store changes
// nothing, and that includes the audit log.
func testAuditOnRepeat(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)
	r := provider("payments", v100)
	mustPublish(t, h, r, f)
	mustPublish(t, h, r, f)

	if n := len(publishEntries(t, h)); n != 1 {
		t.Fatalf("%d audit entries after a repeat, want 1", n)
	}
}

func testGetCopy(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)
	r := provider("payments", v100)
	mustPublish(t, h, r, f)

	got, err := h.Store.Get(t.Context(), r.Address, r.Version)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	got.Archives[0].SHA256 = sumB

	list, err := h.Store.List(t.Context(), r.Address)
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %+v, %v", list, err)
	}

	list[0].Archives[0].Size = 999

	again, err := h.Store.Get(t.Context(), r.Address, r.Version)
	if err != nil || !again.SameContent(r) || again.Archives[0].Size != archiveSize {
		t.Fatalf("a change of a result changed the store: %+v, %v", again, err)
	}
}

func testSignature(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)
	signed := provider("payments", v100)
	mustPublish(t, h, signed, f)

	got, err := h.Store.Get(t.Context(), signed.Address, v100)
	if err != nil || !got.SameContent(signed) || got.KeyFingerprint != signed.KeyFingerprint {
		t.Fatalf("Get = %+v, %v", got, err)
	}

	// The same archives with another signature are other content.
	other := signed
	other.SignatureSHA256 = sumA

	if err := PublishHeld(t.Context(), h.Store, other, f, entry(acme)); !errors.Is(err, registry.ErrVersionExists) {
		t.Fatalf("Publish with another signature = %v, want ErrVersionExists", err)
	}
}

func testProtocols(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)
	r := provider("payments", v100)
	r.Protocols = []string{protocolV5, protocolV6}
	mustPublish(t, h, r, f)

	got, err := h.Store.Get(t.Context(), r.Address, v100)
	if err != nil || !slices.Equal(got.Protocols, []string{protocolV5, protocolV6}) {
		t.Fatalf("Get = %+v, %v; want the protocols 5.0 and 6.0", got, err)
	}

	other := r
	other.Protocols = []string{protocolV5}

	if err := PublishHeld(t.Context(), h.Store, other, f, entry(acme)); !errors.Is(err, registry.ErrVersionExists) {
		t.Fatalf("Publish with other protocols = %v, want ErrVersionExists", err)
	}
}

func testBadProtocols(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)

	for name, protocols := range map[string][]string{
		"none":          nil,
		"empty text":    {""},
		"not a version": {"five"},
		"with a comma":  {"5.0,6.0"},
		"repeated":      {protocolV5, protocolV5},
		"falling":       {protocolV6, protocolV5},
		"too many":      {"1.0", "2.0", "3.0", "4.0", protocolV5},
	} {
		r := provider("payments", v100)
		r.Protocols = protocols

		if err := PublishHeld(t.Context(), h.Store, r, f, entry(acme)); !errors.Is(err, registry.ErrInvalid) {
			t.Fatalf("%s: Publish = %v, want ErrInvalid", name, err)
		}
	}
}

func testUnsignedProvider(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)
	r := provider("payments", v100)
	r.SignatureFile, r.SignatureSHA256, r.KeyFingerprint = "", "", ""

	if err := PublishHeld(t.Context(), h.Store, r, f, entry(acme)); !errors.Is(err, registry.ErrInvalid) {
		t.Fatalf("Publish of an unsigned provider = %v, want ErrInvalid", err)
	}

	if _, err := h.Store.Get(t.Context(), r.Address, v100); !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("Get after a refused publish = %v, want ErrNotFound", err)
	}
}

func testAddresses(t *testing.T, h Harness) {
	t.Helper()

	// Several providers with several versions each: a second version of one
	// provider does not make a second address.
	want := []string{"delta", "eta", otherPlugin, addressModule, "vault"}

	publishAddresses(t, h)

	got := readAddresses(t, h, want)

	if !slices.Equal(got, want) {
		t.Fatalf("addresses = %v, want %v", got, want)
	}

	// The module of acme and the provider of beta stay out of the pages of
	// the providers of acme.
	modules, _, err := h.Store.Addresses(t.Context(), acme, registry.KindModule, "", registry.MaxAddressPage)
	if err != nil || len(modules) != 1 || modules[0].Name != addressModule || modules[0].System != addressSystem {
		t.Fatalf("module addresses = %+v, %v, want the module of acme", modules, err)
	}

	inBeta, _, err := h.Store.Addresses(t.Context(), beta, registry.KindProvider, "", registry.MaxAddressPage)
	if err != nil || len(inBeta) != 1 || inBeta[0].Name != "other" {
		t.Fatalf("providers of beta = %+v, %v, want the provider of beta", inBeta, err)
	}
}

// publishAddresses publishes the fixtures of the address cases: five providers
// of acme with two versions each, one provider of beta, and one module of acme
// that shares the name of a provider.
func publishAddresses(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)
	fb := homed(t, h, beta)

	for _, name := range []string{"vault", "delta", addressModule, "eta", "ledger"} {
		mustPublish(t, h, provider(name, v100), f)
		mustPublish(t, h, provider(name, "1.1.0"), f)
	}

	other := provider("other", v100)
	other.Address = address(beta, registry.KindProvider, "other", "")
	mustPublish(t, h, other, fb)

	mustPublish(t, h, moduleRelease(addressModule, addressSystem), f)
}

// moduleRelease returns a valid module release of the namespace acme.
func moduleRelease(name, system string) registry.Release {
	return registry.Release{
		State:           registry.Published,
		Address:         address(acme, registry.KindModule, name, system),
		Version:         v100,
		SumsFile:        "",
		SumsSHA256:      "",
		SignatureFile:   "",
		SignatureSHA256: "",
		KeyFingerprint:  "",
		Protocols:       nil,
		PublishedBy:     publisher,
		PublishedAt:     time.UnixMilli(fixtureT).UTC(),
		Archives: []registry.Archive{{
			Platform: "",
			FileName: name + ".zip",
			SHA256:   sumB,
			Size:     1,
			H1:       "", // Fixture that no install reads.
		}},
		Files: nil,
	}
}

// testModuleAddresses proves that the pages of the modules of a namespace
// hold every module once, in order, also when modules share a name.
func testModuleAddresses(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)

	// Two modules share the name payments and one name holds a dash, so a
	// cursor of a name alone cannot page them.
	want := []string{
		"net/" + addressSystem,
		addressModule + "/" + addressSystem,
		addressModule + "/gcp",
		"payments-core/" + addressSystem,
	}

	for _, a := range [][2]string{
		{addressModule, addressSystem}, {addressModule, "gcp"}, {"payments-core", addressSystem}, {"net", addressSystem},
	} {
		mustPublish(t, h, moduleRelease(a[0], a[1]), f)
	}

	if got := readModuleAddresses(t, h, len(want)); !slices.Equal(got, want) {
		t.Fatalf("module addresses = %v, want %v", got, want)
	}
}

// readModuleAddresses reads the pages of the modules of acme one address at a
// time until the store reports no next page, and returns every key in order.
func readModuleAddresses(t *testing.T, h Harness, maxPages int) []string {
	t.Helper()

	var (
		got   []string
		after string
	)

	for pages := 0; ; pages++ {
		if pages > maxPages {
			t.Fatalf("the pages did not end after %d pages", pages)
		}

		page, next, err := h.Store.Addresses(t.Context(), acme, registry.KindModule, after, 1)
		if err != nil {
			t.Fatalf("Addresses(after %q): %v", after, err)
		}

		if len(page) == 0 {
			t.Fatalf("Addresses(after %q) = no address before the last page", after)
		}

		got = append(got, modulePageKeys(t, page, after)...)

		if next == "" {
			return got
		}

		if last := registry.AddressKey(page[len(page)-1]); next != last {
			t.Fatalf("next cursor = %q, want the key of the last address %q", next, last)
		}

		after = next
	}
}

// modulePageKeys checks one page of modules and returns its keys.
func modulePageKeys(t *testing.T, page []registry.Address, after string) []string {
	t.Helper()

	keys := make([]string, 0, len(page))

	for i, a := range page {
		if a.Namespace != acme || a.Kind != registry.KindModule {
			t.Fatalf("Addresses(after %q)[%d] = %+v, want a module of acme", after, i, a)
		}

		if i > 0 && registry.CompareAddresses(page[i-1], a) >= 0 {
			t.Fatalf("Addresses(after %q) = %+v, want addresses in order", after, page)
		}

		keys = append(keys, registry.AddressKey(a))
	}

	return keys
}

// readAddresses reads the pages of the providers of acme with the address page
// size until the store reports no next page, and returns every name in order.
func readAddresses(t *testing.T, h Harness, want []string) []string {
	t.Helper()

	var got []string

	after := ""

	for pages := 0; ; pages++ {
		if pages > len(want) {
			t.Fatalf("the pages did not end after %d pages", pages)
		}

		page, next, err := h.Store.Addresses(t.Context(), acme, registry.KindProvider, after, addressPageSize)
		if err != nil {
			t.Fatalf("Addresses(after %q): %v", after, err)
		}

		if len(page) == 0 {
			t.Fatalf("Addresses(after %q) = no address before the last page", after)
		}

		got = append(got, addressNames(t, page, after)...)

		if next == "" {
			return got
		}

		if next != page[len(page)-1].Name {
			t.Fatalf("next cursor = %q, want the last name %q", next, page[len(page)-1].Name)
		}

		after = next
	}
}

// addressNames checks one page of providers and returns its names.
func addressNames(t *testing.T, page []registry.Address, after string) []string {
	t.Helper()

	names := make([]string, 0, len(page))

	for i, a := range page {
		if a.Namespace != acme || a.Kind != registry.KindProvider || a.System != "" {
			t.Fatalf("Addresses(after %q)[%d] = %+v, want a provider of acme", after, i, a)
		}

		if a.Name <= after {
			t.Fatalf("Addresses(after %q) returned %q, want a name after the cursor", after, a.Name)
		}

		if i > 0 && page[i-1].Name >= a.Name {
			t.Fatalf("Addresses(after %q) = %+v, want names in order", after, page)
		}

		names = append(names, a.Name)
	}

	return names
}

// testAddressesBadCursor proves that a cursor that does not hold the name,
// and for a module the system, of an address of the kind is refused.
func testAddressesBadCursor(t *testing.T, h Harness) {
	t.Helper()

	homed(t, h, acme)

	for _, tc := range []struct {
		kind   registry.Kind
		cursor string
	}{
		{registry.KindProvider, "a/b"},
		{registry.KindProvider, "Payments"},
		{registry.KindModule, "vpc"},
		{registry.KindModule, "vpc/AWS"},
		{registry.KindModule, "/aws"},
		{registry.KindModule, "vpc/"},
	} {
		_, _, err := h.Store.Addresses(t.Context(), acme, tc.kind, tc.cursor, registry.MaxAddressPage)
		if !errors.Is(err, registry.ErrInvalid) {
			t.Fatalf("Addresses(%s, cursor %q) = %v, want ErrInvalid", tc.kind, tc.cursor, err)
		}
	}
}

func testAddressesBadLimit(t *testing.T, h Harness) {
	t.Helper()

	homed(t, h, acme)

	for _, limit := range []int{0, -1, registry.MaxAddressPage + 1} {
		_, _, err := h.Store.Addresses(t.Context(), acme, registry.KindProvider, "", limit)
		if !errors.Is(err, registry.ErrInvalid) {
			t.Fatalf("Addresses(limit %d) = %v, want ErrInvalid", limit, err)
		}
	}
}

func testAddressesBadKind(t *testing.T, h Harness) {
	t.Helper()

	homed(t, h, acme)

	_, _, err := h.Store.Addresses(t.Context(), acme, "pulumi", "", registry.MaxAddressPage)
	if !errors.Is(err, registry.ErrInvalid) {
		t.Fatalf("Addresses = %v, want ErrInvalid", err)
	}
}

func mustPublish(t *testing.T, h Harness, r registry.Release, f namespace.Fence) {
	t.Helper()

	if err := PublishHeld(t.Context(), h.Store, r, f, entry(r.Address.Namespace)); err != nil {
		t.Fatalf("Publish(%s %s): %v", r.Address.Name, r.Version, err)
	}
}

func expectNoReleases(t *testing.T, h Harness, addr registry.Address) {
	t.Helper()

	got, err := h.Store.List(t.Context(), addr)
	if err != nil || len(got) != 0 {
		t.Fatalf("List after a refused publish = %+v, %v; want none", got, err)
	}
}

// testPublishRemovedKey holds the rule that the store checks the signing key in
// the transaction of the publish: a key removed after the checks of the service
// refuses the publish, and nothing is stored or audited.
func testPublishRemovedKey(t *testing.T, h Harness) {
	t.Helper()

	f := homed(t, h, acme)
	r := provider("payments", v100)

	if err := h.Keys.RemoveKey(t.Context(), acme, fingerprint, f, keyEntry(acme)); err != nil {
		t.Fatalf("RemoveKey: %v", err)
	}

	err := PublishHeld(t.Context(), h.Store, r, f, entry(acme))
	if !errors.Is(err, registry.ErrKeyNotFound) {
		t.Fatalf("Publish = %v, want ErrKeyNotFound", err)
	}

	expectNoReleases(t, h, r.Address)

	if n := len(publishEntries(t, h)); n != 0 {
		t.Fatalf("%d publish audit entries after a refusal, want 0", n)
	}
}

// testPublishUnknownKey holds the same rule for a key of another namespace: a
// key is trusted for the namespace that registered it only.
func testPublishUnknownKey(t *testing.T, h Harness) {
	t.Helper()

	homed(t, h, acme)
	other := h.Namespace(t, beta)

	r := provider("payments", v100)
	r.Address = address(beta, registry.KindProvider, "payments", "")

	err := PublishHeld(t.Context(), h.Store, r, other, entry(beta))
	if !errors.Is(err, registry.ErrKeyNotFound) {
		t.Fatalf("Publish = %v, want ErrKeyNotFound", err)
	}

	expectNoReleases(t, h, r.Address)
}

// rawFlags runs the file flag queries of an SQL adapter with no check in
// front of them, so that the suite can send a digest that the store refuses.
type rawFlags struct {
	// Flag runs the flag update for the digest and returns the count of
	// changed rows.
	Flag func(ctx context.Context, addr registry.Address, version, digest string) (int64, error)
	// Text reads the stored text of the file flags of the release.
	Text func(ctx context.Context, addr registry.Address, version string) (string, error)
	// Set writes text as the file flags of every release, with no check in
	// front of the schema.
	Set func(ctx context.Context, text string) error
}

// RunRawFileFlags sends hostile digests straight to the flag query of an SQL
// adapter, as if every check in front of it failed. The query must store each
// digest as one literal key: a dot, a quote or a path in a digest selects no
// other member and adds no other key. A read through the store must then fail
// closed, because a stored key that is not a SHA-256 is not valid.
//
// flagSQL runs the flag update for the digest and returns the count of changed
// rows. readText reads the stored text of the file flags of the release.
// setText writes a text as the file flags of every release, with no check in
// front of the schema.
func RunRawFileFlags(
	t *testing.T,
	h Harness,
	flagSQL func(ctx context.Context, addr registry.Address, version, digest string) (int64, error),
	readText func(ctx context.Context, addr registry.Address, version string) (string, error),
	setText func(ctx context.Context, text string) error,
) {
	t.Helper()
	raw := rawFlags{Flag: flagSQL, Text: readText, Set: setText}
	ctx := t.Context()
	f := homed(t, h, acme)
	rel := provider("payments", v100)
	mustPublish(t, h, rel, f)
	hostile := []string{
		"a.b",
		`a"b`,
		"$.x",
		`x"]`,
		`a\b`,
		"a[0]",
		sumA + `"."` + sumB,
		"$",
	}
	for _, digest := range hostile {
		n, err := raw.Flag(ctx, rel.Address, v100, digest)
		if err != nil || n != 1 {
			t.Fatalf("flag %q: %d rows, %v", digest, n, err)
		}
		// A repeat changes no row.
		if n, err = raw.Flag(ctx, rel.Address, v100, digest); err != nil || n != 0 {
			t.Fatalf("repeat flag %q: %d rows, %v", digest, n, err)
		}
	}
	text, err := raw.Text(ctx, rel.Address, v100)
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string]json.RawMessage
	if err = json.Unmarshal([]byte(text), &stored); err != nil {
		t.Fatalf("stored flags %q: %v", text, err)
	}
	got := slices.Sorted(maps.Keys(stored))
	want := slices.Sorted(slices.Values(hostile))
	if !slices.Equal(got, want) {
		t.Fatalf("stored keys: got %q, want %q", got, want)
	}
	if _, err = h.Store.ProviderFileFlags(ctx, rel.Address, v100); !errors.Is(err, registry.ErrInvalid) {
		t.Fatalf("read of hostile flags: %v, want registry.ErrInvalid", err)
	}
	if rows, listErr := h.Store.ListUnflagged(ctx, rel.Address); listErr != nil || len(rows) != 0 {
		t.Fatalf("index with hostile flags: %v, %v", rows, listErr)
	}
	checkFlagsSchema(t, raw)
}

// checkFlagsSchema checks that the schema refuses stored file flags that are
// not a JSON object or that are over registry.MaxFileFlagsBytes.
func checkFlagsSchema(t *testing.T, raw rawFlags) {
	t.Helper()
	ctx := t.Context()
	big := `{"` + strings.Repeat("a", registry.MaxFileFlagsBytes) + `":1}`
	for _, text := range []string{"", "[]", `"x"`, "1", "null", "not json", "{", big} {
		if err := raw.Set(ctx, text); err == nil {
			t.Fatalf("the schema stored file flags %.40q", text)
		}
	}
	if err := raw.Set(ctx, "{}"); err != nil {
		t.Fatalf("the schema refused empty file flags: %v", err)
	}
}

// otherPlugin is a second plugin name of the address cases.
const otherPlugin = "ledger"

// testPluginNamespaces proves that the pages hold each namespace that holds the
// plugin once, in the order of the names, and no namespace that holds the name
// under another kind.
func testPluginNamespaces(t *testing.T, h Harness) {
	t.Helper()

	in := func(ns namespace.Name, name, version string) registry.Release {
		r := plugin(name, version)
		r.Address.Namespace = ns

		return r
	}

	fa, fb, fc := homed(t, h, acme), homed(t, h, beta), homed(t, h, "gamma")

	checkWithdrawnPluginNames(t, h)

	mustPublish(t, h, in(beta, addressModule, v100), fb)
	mustPublish(t, h, in(acme, addressModule, v100), fa)
	mustPublish(t, h, in(acme, addressModule, "1.1.0"), fa)
	mustPublish(t, h, in(acme, otherPlugin, v100), fa)

	other := provider(addressModule, v100)
	other.Address.Namespace = "gamma"
	mustPublish(t, h, other, fc)

	for _, tc := range []struct {
		name  string
		after namespace.Name
		limit int
		want  []namespace.Name
	}{
		{addressModule, "", registry.MaxAddressPage, []namespace.Name{acme, beta}},
		{addressModule, "", 1, []namespace.Name{acme}},
		{addressModule, acme, 1, []namespace.Name{beta}},
		{addressModule, beta, 1, nil},
		{otherPlugin, "", 2, []namespace.Name{acme}},
		{"unknown", "", 2, nil},
	} {
		got, err := h.Store.PluginNamespaces(t.Context(), tc.name, tc.after, tc.limit)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf(
				"namespaces of %s after %q, limit %d = %v, %v; want %v",
				tc.name,
				tc.after,
				tc.limit,
				got,
				err,
				tc.want,
			)
		}
	}
}

// checkWithdrawnPluginNames checks that a page includes names with only a
// withdrawn release and compares punctuation and digits by byte.
func checkWithdrawnPluginNames(t *testing.T, h Harness) {
	t.Helper()

	const (
		name                 = "withdrawn"
		dash  namespace.Name = "team-a"
		digit namespace.Name = "team0"
	)

	for ns, state := range map[namespace.Name]registry.State{digit: registry.Revoked, dash: registry.Retracted} {
		f := homed(t, h, ns)
		r := plugin(name, v100)
		r.Address.Namespace = ns
		mustPublish(t, h, r, f)
		e := entry(ns)
		e.Action, e.Reason = "registry:manage", "the plugin cannot start"
		move := registry.Move{Address: r.Address, Version: r.Version, Target: state}
		if err := h.Store.Move(t.Context(), move, f, e); err != nil {
			t.Fatalf("move %s to %s: %v", ns, state, err)
		}
	}

	for after, want := range map[namespace.Name]namespace.Name{"": dash, dash: digit} {
		got, err := h.Store.PluginNamespaces(t.Context(), name, after, 1)
		if err != nil || len(got) != 1 || got[0] != want {
			t.Errorf("namespaces after %q = %v, %v; want %q", after, got, err, want)
		}
	}
}

func testPluginNamespacesInvalid(t *testing.T, h Harness) {
	t.Helper()

	for _, tc := range []struct {
		name  string
		after namespace.Name
		limit int
	}{
		{"", "", 1},
		{"Payments", "", 1},
		{"pay/ments", "", 1},
		{addressModule, "../acme", 1},
		{addressModule, "", 0},
		{addressModule, "", registry.MaxAddressPage + 1},
	} {
		got, err := h.Store.PluginNamespaces(t.Context(), tc.name, tc.after, tc.limit)
		if !errors.Is(err, registry.ErrInvalid) || got != nil {
			t.Errorf(
				"namespaces of %q after %q, limit %d = %v, %v; want ErrInvalid",
				tc.name,
				tc.after,
				tc.limit,
				got,
				err,
			)
		}
	}
}
