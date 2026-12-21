package service_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/registry/memholds"
	"opendustpan.org/opendustpan/internal/registry/pgpfixture"
	"opendustpan.org/opendustpan/internal/registry/releasecheck"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/blob/blobtest"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
	"opendustpan.org/opendustpan/pkg/registry/pgpverify"
)

const (
	acme    namespace.Name = "acme"
	beta    namespace.Name = "beta"
	subject                = "user:ada"
)

// addressCall records one call of memStore.Addresses: the limit of the call,
// the number of address rows that the store read, and the number of addresses
// that the call returned.
type addressCall struct {
	limit    int
	rows     int
	returned int
}

// memStore is registry.Store and registry.KeyStore in memory.
type memStore struct {
	*memholds.Holds

	// afterHold, when it is not nil, gets the answer of each HoldBlobs call.
	afterHold func(err error)
	// ids holds the ID of each namespace. A test of the delete side sets it.
	ids map[namespace.Name]namespace.ID

	flagged map[string][]string
	// flagsErr, when it is not nil, is the answer of each ProviderFileFlags call.
	flagsErr error
	// beforeFlag runs at the start of FlagProviderFile when it is not nil.
	beforeFlag func()
	mu         sync.Mutex
	releases   map[string]registry.Release
	keys       map[namespace.Name][]registry.KeyRecord
	audits     []audit.Entry
	// addressCalls records each Addresses call, oldest first.
	addressCalls []addressCall
	// beforeCommit, when it is not nil, runs at the start of Publish, before the
	// key check. A test uses it to remove a key between the checks of the
	// service and the commit.
	beforeCommit func()
	// publishErr, when it is not nil, is the answer of the next Publish call
	// after beforeCommit. A test uses it for a write that fails in the commit.
	publishErr error
}

func newMemStore() *memStore {
	m := &memStore{
		Holds: nil, ids: nil, afterHold: nil,
		flagged: map[string][]string{}, flagsErr: nil, beforeFlag: nil,
		mu: sync.Mutex{}, releases: map[string]registry.Release{}, keys: map[namespace.Name][]registry.KeyRecord{},
		audits: nil, addressCalls: nil, beforeCommit: nil, publishErr: nil,
	}

	// The lifecycle of an operation has its own suite: each claim with a token is
	// live here.
	m.Holds = &memholds.Holds{
		Lock:  &m.mu,
		Fence: func(namespace.Fence) error { return nil },
		ID:    func(ns namespace.Name) namespace.ID { return m.ids[ns] },
		Named: func(_ namespace.ID, hash string) bool {
			for k := range m.releases {
				if slices.Contains(m.releases[k].FileHashes(), hash) {
					return true
				}
			}

			return false
		},
		Live:   func(c durable.Claim) bool { return c.Token > 0 },
		Append: func(e audit.Entry) { m.audits = append(m.audits, e) },
	}

	return m
}

func relKey(a registry.Address, v string) string {
	return fmt.Sprintf("%s/%s/%s/%s/%s", a.Namespace, a.Kind, a.Name, a.System, v)
}

func (m *memStore) Publish(
	_ context.Context, r registry.Release, hold registry.BlobHold, fence namespace.Fence, e audit.Entry,
) error {
	if err := r.Validate(); err != nil {
		return fmt.Errorf("validate: %w", err)
	}

	if m.beforeCommit != nil {
		m.beforeCommit()
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.publishErr != nil {
		err := m.publishErr
		m.publishErr = nil

		return err
	}

	// The contract of the port: the key is trusted at the time of the write.
	// A module has no signature and no key.
	if r.KeyFingerprint != "" && !slices.ContainsFunc(m.keys[r.Address.Namespace], func(k registry.KeyRecord) bool {
		return k.Key.Fingerprint == r.KeyFingerprint
	}) {
		return registry.ErrKeyNotFound
	}

	if old, ok := m.releases[relKey(r.Address, r.Version)]; ok {
		if old.SameContent(r) {
			m.End(fence.Namespace, hold)

			return nil
		}

		return registry.ErrVersionExists
	}

	if err := m.Commit(fence.Namespace, hold, r.FileHashes()); err != nil {
		return fmt.Errorf("end the hold: %w", err)
	}

	m.releases[relKey(r.Address, r.Version)] = r
	m.audits = append(m.audits, e)

	return nil
}

func (m *memStore) HoldBlobs(ctx context.Context, hold registry.BlobHold, fence namespace.Fence) error {
	err := m.Holds.HoldBlobs(ctx, hold, fence)
	if m.afterHold != nil {
		m.afterHold(err)
	}

	if err != nil {
		return fmt.Errorf("hold blobs: %w", err)
	}

	return nil
}

func (m *memStore) Get(_ context.Context, a registry.Address, v string) (registry.Release, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	r, ok := m.releases[relKey(a, v)]
	if !ok {
		return registry.Release{}, registry.ErrNotFound
	}

	return r, nil
}

func (m *memStore) List(_ context.Context, a registry.Address) ([]registry.Release, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	out := make([]registry.Release, 0, len(m.releases))

	for k := range m.releases {
		if m.releases[k].Address == a {
			out = append(out, m.releases[k])
		}
	}

	slices.SortFunc(out, func(x, y registry.Release) int { return registry.CompareVersions(x.Version, y.Version) })

	return out, nil
}

func (m *memStore) Addresses(
	_ context.Context, ns namespace.Name, kind registry.Kind, after string, limit int,
) ([]registry.Address, string, error) {
	if limit < 1 || limit > registry.MaxAddressPage {
		return nil, "", fmt.Errorf("%w: limit %d", registry.ErrInvalid, limit)
	}

	// Defense in depth: the callers check the cursor too; the store refuses a
	// cursor that does not hold an address of the kind.
	cursor, err := registry.ParseAddressKey(ns, kind, after)
	if err != nil {
		return nil, "", err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	seen := map[registry.Address]bool{}
	out := []registry.Address{}

	for k := range m.releases {
		a := m.releases[k].Address
		if a.Namespace == ns && a.Kind == kind && !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}

	slices.SortFunc(out, registry.CompareAddresses)

	if cursor.Name != "" {
		out = slices.DeleteFunc(out, func(a registry.Address) bool {
			return registry.CompareAddresses(a, cursor) <= 0
		})
	}

	// The store reads one address more than the page, as the SQL store does,
	// so that the extra address tells whether a next page exists.
	rows := min(limit+1, len(out))
	out = out[:rows]

	next := ""

	if len(out) > limit {
		out = out[:limit]
		next = registry.AddressKey(out[limit-1])
	}

	m.addressCalls = append(m.addressCalls, addressCall{limit: limit, rows: rows, returned: len(out)})

	return out, next, nil
}

func (m *memStore) AddKey(_ context.Context, k registry.KeyRecord, _ namespace.Fence, e audit.Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.keys[k.Namespace] = append(m.keys[k.Namespace], k)
	m.audits = append(m.audits, e)

	return nil
}

func (m *memStore) RemoveKey(_ context.Context, ns namespace.Name, fp string, _ namespace.Fence, e audit.Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	before := len(m.keys[ns])
	m.keys[ns] = slices.DeleteFunc(m.keys[ns], func(k registry.KeyRecord) bool { return k.Key.Fingerprint == fp })

	if len(m.keys[ns]) == before {
		return registry.ErrKeyNotFound
	}

	m.audits = append(m.audits, e)

	return nil
}

func (m *memStore) Keys(_ context.Context, ns namespace.Name) ([]registry.KeyRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Clone(m.keys[ns]), nil
}

// nsStub answers the namespaces of a test.
type nsStub map[namespace.Name]namespace.Namespace

func (n nsStub) GetNamespace(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	ns, ok := n[name]
	if !ok {
		return namespace.Namespace{}, namespace.ErrNotFound
	}

	return ns, nil
}

// flipBlobs is a blob.Store that changes the bytes of a staged key the second
// time that the key is read, as a store that fails or an attacker with write
// access would.
type flipBlobs struct {
	blob.Store

	mu    sync.Mutex
	reads map[blob.Key]int
	flip  bool
	// beforePut, when it is not nil, runs at the start of each Put.
	beforePut func(key blob.Key)
}

func (f *flipBlobs) Put(ctx context.Context, key blob.Key, r io.Reader) error {
	if f.beforePut != nil {
		f.beforePut(key)
	}

	// A real blob store stops a write of a request that ended.
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("put: %w", err)
	}

	if err := f.Store.Put(ctx, key, r); err != nil {
		return fmt.Errorf("put: %w", err)
	}

	return nil
}

func (f *flipBlobs) Get(ctx context.Context, key blob.Key) (io.ReadCloser, error) {
	r, err := f.Store.Get(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("get: %w", err)
	}

	f.mu.Lock()
	f.reads[key]++
	n := f.reads[key]
	f.mu.Unlock()

	if !f.flip || !strings.Contains(key.String(), "/staging/") || n < 2 {
		return r, nil
	}

	data, readErr := io.ReadAll(r)
	closeQuietly(r)

	if readErr != nil {
		return nil, fmt.Errorf("read: %w", readErr)
	}

	if len(data) > 0 {
		data[0] ^= 0xff
	}

	return io.NopCloser(bytes.NewReader(data)), nil
}

// closeQuietly closes c. A failed close of a test double is not a result.
func closeQuietly(c io.Closer) {
	_ = c.Close() //nolint:errcheck // A failed close of a test double is not a result.
}

// env is a service with a fresh blob directory, store and two namespaces.
type env struct {
	svc    *service.Service
	store  *memStore
	blobs  blob.Store
	ids    map[namespace.Name]namespace.ID
	caller *service.Caller
	now    time.Time
	aud    *memAudit
	// logs holds the log lines of the service; failures counts the audit failures.
	logs     *bytes.Buffer
	failures *int
}

// memAudit is an audit store for a test. It holds the appended entries in
// memory, and it fails every append when err is set.
type memAudit struct {
	mu      sync.Mutex
	entries []audit.Entry
	// server holds the entries of the installation scope.
	server []audit.Entry
	err    error
}

func newMemAudit() *memAudit {
	return &memAudit{mu: sync.Mutex{}, entries: nil, server: nil, err: nil}
}

// AppendServer records e as an entry of the installation scope, or returns the
// error of the audit store. It refuses an entry of another scope, as the real
// store does.
func (m *memAudit) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.err != nil {
		return audit.Entry{}, m.err
	}

	if e.Namespace != audit.ServerScope {
		return audit.Entry{}, audit.ErrInvalidEntry
	}

	if err := e.Validate(); err != nil {
		return audit.Entry{}, fmt.Errorf("validate: %w", err)
	}

	m.server = append(m.server, e)

	return e, nil
}

// Append records e, or returns the error of the audit store.
func (m *memAudit) Append(_ context.Context, _ namespace.Fence, e audit.Entry) (audit.Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.err != nil {
		return audit.Entry{}, m.err
	}

	m.entries = append(m.entries, e)

	return e, nil
}

// namespaceEntries returns a copy of the entries of the namespaces.
func (m *memAudit) namespaceEntries() []audit.Entry {
	m.mu.Lock()
	defer m.mu.Unlock()

	return append([]audit.Entry(nil), m.entries...)
}

// serverEntries returns a copy of the entries of the installation scope.
func (m *memAudit) serverEntries() []audit.Entry {
	m.mu.Lock()
	defer m.mu.Unlock()

	return append([]audit.Entry(nil), m.server...)
}

// testAuthz is the authorizer of the service in these tests. It allows each
// action, except each action on the subjects in deny.
type testAuthz struct{ deny map[string]bool }

func (a testAuthz) Authorize(
	_ context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if a.deny[p.Subject] {
		return fmt.Errorf("%w: %s may not %s on %s", identity.ErrDenied, p.Subject, action, obj.String())
	}

	return nil
}

// principalOf returns a person with the given subject.
func principalOf(subject string) identity.Principal {
	var p identity.Principal

	p.Subject, p.Kind = subject, identity.KindPerson

	return p
}

// callerOf returns the caller of the service for subject.
func callerOf(subject string) *service.Caller {
	var by audit.Entry

	by.Channel, by.Kind, by.Outcome, by.SourceIP = audit.ChannelAPI, audit.KindChange, audit.OutcomeSuccess, "192.0.2.1"

	return &service.Caller{Principal: principalOf(subject), By: by}
}

// fixtureNow returns the clock of the service in these tests. It is fixed, and
// the signing keys of the tests are made at this time, so that a key is never
// newer than the clock, whatever the date of the run.
func fixtureNow() time.Time {
	return time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)
}

// newSigner makes a signing key whose creation time is fixtureNow.
func newSigner(tb testing.TB) pgpfixture.Signer {
	tb.Helper()

	return pgpfixture.NewSignerAt(tb, fixtureNow())
}

// namespaceOf returns the namespace record of name with the given ID.
func namespaceOf(name namespace.Name, id namespace.ID, now time.Time) namespace.Namespace {
	return namespace.Namespace{
		CreatedAt: now, ID: id, Name: name, PrimaryInstallation: "eu-west", FailoverVersion: 1,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
}

// config returns the service config of a test over the given stores.
func config(store *memStore, blobs blob.Store, ns nsStub, at time.Time) service.Config {
	return configAudit(store, blobs, ns, at, auditSinks{
		aud: newMemAudit(), logger: slog.New(slog.DiscardHandler), onFail: func() {},
	})
}

// auditSinks are the audit dependencies of a service config: the audit store,
// the logger and the audit failure hook.
type auditSinks struct {
	aud    *memAudit
	logger *slog.Logger
	onFail func()
}

// configAudit returns the service config of a test over the given stores and
// audit sinks.
func configAudit(store *memStore, blobs blob.Store, ns nsStub, at time.Time, sinks auditSinks) service.Config {
	v := pgpverify.Verifier{Now: func() time.Time { return at }}

	return service.Config{
		MaxPluginSpoolsPerPrincipal: 0,
		PluginURLs:                  nil,
		GrantNames:                  nil,
		Grants:                      nil,
		Principals:                  nil,
		TempAdmins:                  nil,
		Store:                       store,
		Keys:                        store,
		Verifier:                    v,
		Inspector:                   v,
		Blobs:                       blobs,
		Namespaces:                  ns,
		Authorizer:                  testAuthz{deny: nil},
		Audit:                       sinks.aud,
		ServerAudit:                 sinks.aud,
		DenialLimiter:               nil,
		Logger:                      sinks.logger,
		OnAuditFailure:              sinks.onFail,
		Now:                         func() time.Time { return at },
		MaxArchiveBytes:             1 << 20,
		MaxReleaseBytes:             3 << 20,
		MaxModuleArchiveBytes:       0,
		MaxPluginSpools:             0,
	}
}

func newEnv(t *testing.T, flip bool) *env {
	t.Helper()

	dir, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blobs: %v", err)
	}

	t.Cleanup(func() { closeQuietly(dir) })

	blobs := &flipBlobs{Store: dir, mu: sync.Mutex{}, reads: map[blob.Key]int{}, flip: flip, beforePut: nil}
	store := newMemStore()
	now := fixtureNow()

	ids := map[namespace.Name]namespace.ID{}
	ns := nsStub{}

	for _, name := range []namespace.Name{acme, beta} {
		ids[name] = namespace.NewID()
		ns[name] = namespaceOf(name, ids[name], now)
	}

	store.ids = ids

	aud := newMemAudit()
	logs := &bytes.Buffer{}
	failures := new(int)

	logger := slog.New(slog.NewTextHandler(logs, nil))

	svc, err := service.New(configAudit(store, blobs, ns, now, auditSinks{
		aud: aud, logger: logger, onFail: func() { *failures++ },
	}))
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	return &env{
		svc: svc, store: store, blobs: blobs, ids: ids, caller: callerOf(subject), now: now, aud: aud,
		logs: logs, failures: failures,
	}
}

// trust registers the key of s in ns, through the service.
func (e *env) trust(t *testing.T, ns namespace.Name, s pgpfixture.Signer) {
	t.Helper()

	if _, err := e.svc.AddKey(context.Background(), e.caller, ns, s.Key.Armored); err != nil {
		t.Fatalf("AddKey: %v", err)
	}
}

// set is an archive set that a build tool writes.
type set struct {
	name, version string
	sums, sig     []byte
	archives      map[string][]byte
	order         []string
	// manifest is the body of the manifest file, or nil for a set without one.
	manifest []byte
}

// manifestFileName is the name that the release tools give the manifest file
// of release 1.0.0 of provider payments.
const manifestFileName = "terraform-provider-payments_1.0.0_manifest.json"

// withManifestFile adds a manifest file with body to s. When listed is true,
// the checksums file lists it with the digest of listedBody, and sg signs the
// checksums file again.
func withManifestFile(t *testing.T, sg pgpfixture.Signer, s *set, body, listedBody []byte) *set {
	t.Helper()

	s.manifest = body

	if listedBody != nil {
		s.sums = append(s.sums, []byte(hashOf(listedBody)+"  "+manifestFileName+"\n")...)
		s.sig = sg.Detach(t, s.sums)
	}

	return s
}

func (s *set) sumsName() string { return releasecheck.SumsName(s.name, s.version) }
func (s *set) sigName() string  { return releasecheck.SignatureName(s.name, s.version) }

// buildSet writes the archive set of a release for the given platforms and signs
// the checksums file with sg.
func buildSet(t *testing.T, sg pgpfixture.Signer, name, version string, platforms ...string) *set {
	t.Helper()

	s := &set{
		name: name, version: version, sums: nil, sig: nil, archives: map[string][]byte{},
		order: make([]string, 0, len(platforms)), manifest: nil,
	}

	var sums strings.Builder

	for _, p := range platforms {
		file := fmt.Sprintf("terraform-provider-%s_%s_%s.zip", name, version, p)
		data := makeZip(t, []zipFile{fileEntry("terraform-provider-"+name, []byte("zip bytes of "+file))})

		fmt.Fprintf(&sums, "%s  %s\n", hashOf(data), file)

		s.archives[file] = data
		s.order = append(s.order, file)
	}

	s.sums = []byte(sums.String())
	s.sig = sg.Detach(t, s.sums)

	return s
}

// hashOf returns the hex SHA-256 of data.
func hashOf(data []byte) string {
	sum := sha256.Sum256(data)

	return hex.EncodeToString(sum[:])
}

// stage stores every file of s and returns the request that names them.
func (e *env) stage(t *testing.T, ns namespace.Name, s *set) service.PublishRequest {
	t.Helper()

	put := func(data []byte) string {
		t.Helper()

		st, err := e.svc.Stage(context.Background(), e.caller, ns, bytes.NewReader(data))
		if err != nil {
			t.Fatalf("Stage: %v", err)
		}

		return st.Token
	}

	files := make([]service.StagedFile, 0, 2+len(s.order))
	files = append(files,
		service.StagedFile{Role: service.RoleSums, Name: s.sumsName(), Token: put(s.sums)},
		service.StagedFile{Role: service.RoleSignature, Name: s.sigName(), Token: put(s.sig)},
	)

	for _, name := range s.order {
		files = append(files, service.StagedFile{Role: service.RoleArchive, Name: name, Token: put(s.archives[name])})
	}

	if s.manifest != nil {
		files = append(files, service.StagedFile{
			Role: service.RoleManifest, Name: manifestFileName, Token: put(s.manifest),
		})
	}

	return service.PublishRequest{
		NamespaceID: "",
		Namespace:   ns, Name: s.name, Version: s.version, Protocols: []string{"5.0"}, Files: files,
	}
}

// listing returns the keys under dir of the registry of the namespace.
func (e *env) listing(t *testing.T, id namespace.ID, dir string) []string {
	t.Helper()

	objects, err := blobtest.ListAll(context.Background(), e.blobs, "namespaces/"+id.String()+"/registry/"+dir)
	if err != nil {
		t.Fatalf("list blobs: %v", err)
	}

	out := make([]string, 0, len(objects))
	for _, o := range objects {
		out = append(out, o.Key.String())
	}

	return out
}

// publish stages s in ns and publishes it.
func (e *env) publish(t *testing.T, ns namespace.Name, s *set) (registry.Release, error) {
	t.Helper()

	return e.svc.Publish(context.Background(), e.caller, e.stage(t, ns, s))
}

func (m *memStore) Move(
	_ context.Context,
	move registry.Move,
	fence namespace.Fence,
	e audit.Entry,
) error {
	addr, version := move.Address, move.Version
	m.mu.Lock()
	defer m.mu.Unlock()
	if addr.Namespace != fence.Namespace {
		return namespace.ErrFenced
	}
	k := relKey(addr, version)
	rel, ok := m.releases[k]
	if !ok {
		return registry.ErrNotFound
	}
	updated, changed, err := rel.State.Transition(move.Target, e)
	if err != nil || !changed {
		return err
	}
	rel.State = move.Target
	m.releases[k] = rel
	m.audits = append(m.audits, updated)
	return nil
}

func (m *memStore) FlagProviderFile(
	ctx context.Context,
	ref registry.FileRef,
	fence namespace.Fence,
	e audit.Entry,
) error {
	addr, version, sum := ref.Address, ref.Version, ref.SHA256
	m.mu.Lock()
	hook := m.beforeFlag
	m.mu.Unlock()
	if hook != nil {
		hook()
	}
	// A SQL store fails a write on a canceled context. The fake does the same,
	// so that a test sees a flag write that uses the request context.
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("flag the provider file: %w", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if fence.Namespace != addr.Namespace {
		return namespace.ErrFenced
	}
	if e.Namespace != fence.Namespace || e.Validate() != nil {
		return audit.ErrInvalidEntry
	}
	k := relKey(addr, version)
	rel, ok := m.releases[k]
	if !ok || !slices.Contains(rel.FileHashes(), sum) {
		return registry.ErrNotFound
	}
	if slices.Contains(m.flagged[k], sum) {
		return nil
	}
	m.flagged[k] = append(m.flagged[k], sum)
	m.audits = append(m.audits, e)
	return nil
}

func (m *memStore) ProviderFileFlags(_ context.Context, addr registry.Address, version string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.flagsErr != nil {
		return nil, m.flagsErr
	}
	k := relKey(addr, version)
	if _, ok := m.releases[k]; !ok {
		return nil, registry.ErrNotFound
	}
	return slices.Clone(m.flagged[k]), nil
}

func (m *memStore) ListUnflagged(ctx context.Context, addr registry.Address) ([]registry.Release, error) {
	rows, err := m.List(ctx, addr)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.DeleteFunc(rows, func(rel registry.Release) bool {
		version := rel.Version
		return len(m.flagged[relKey(addr, version)]) > 0
	}), nil
}

func (m *memStore) PluginNamespaces(
	_ context.Context, name string, after namespace.Name, limit int,
) ([]namespace.Name, error) {
	if err := registry.CheckPluginNamespacesPage(name, after, limit); err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	out := []namespace.Name{}

	for k := range m.releases {
		a := m.releases[k].Address
		if a.Kind == registry.KindPlugin && a.Name == name && a.Namespace > after &&
			!slices.Contains(out, a.Namespace) {
			out = append(out, a.Namespace)
		}
	}

	slices.Sort(out)

	return out[:min(limit, len(out))], nil
}

// clearFlags removes every file flag, so that a test can run the integrity
// check of a damaged file again.
func (m *memStore) clearFlags() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.flagged = map[string][]string{}
}
