package itemkeycleanup_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/itemkeycleanup"
	"opendustpan.org/opendustpan/internal/scopeaudit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/secret"
)

const (
	acme  = namespace.ID("ns-aaaaaaaaaaaaaaaaaaaa")
	other = namespace.ID("ns-bbbbbbbbbbbbbbbbbbbb")
	// attempt is the attempt part of the keys that the tests write.
	attempt = "aaaaaaaaaaaaaaaaaaaa"
)

var errDown = errors.New("test: the dependency is down")

// testNow is the time of both clocks.
func testNow() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }

// blobStore is a blob.Store in memory. onDelete, when set, runs before each
// delete of an item key, and its error is the answer of the delete.
type blobStore struct {
	data     map[blob.Key][]byte
	modified map[blob.Key]time.Time
	onDelete func(ctx context.Context) error
	clock    time.Time
	mu       sync.Mutex
}

func (s *blobStore) Put(_ context.Context, key blob.Key, r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return errDown
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.data[key], s.modified[key] = data, s.clock

	return nil
}

func (s *blobStore) Get(_ context.Context, key blob.Key) (io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, ok := s.data[key]
	if !ok {
		return nil, blob.ErrNotFound
	}

	return io.NopCloser(bytes.NewReader(data)), nil
}

func (s *blobStore) Delete(ctx context.Context, key blob.Key) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.onDelete != nil && !strings.Contains(key.String(), "clock-probe") {
		if err := s.onDelete(ctx); err != nil {
			return err
		}
	}

	delete(s.data, key)

	return nil
}

func (s *blobStore) ListPage(_ context.Context, req blob.PageRequest) (blob.Page, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var objects []blob.Object

	for key := range s.data {
		if strings.HasPrefix(key.String(), req.Prefix) {
			objects = append(objects, blob.Object{Key: key, ModifiedAt: s.modified[key]})
		}
	}

	slices.SortFunc(objects, func(a, b blob.Object) int { return strings.Compare(a.Key.String(), b.Key.String()) })

	return blob.PageOf(objects, req), nil
}

func (s *blobStore) Ping(context.Context) error { return nil }

// seed stores an item key blob of ns with the given age, and returns its key.
func (s *blobStore) seed(ns namespace.ID, age time.Duration) blob.Key {
	key := blob.Key("namespaces/" + string(ns) + "/item-keys/" + string(secret.NewItemKeyID()) + "/v1-" + attempt)

	s.mu.Lock()
	defer s.mu.Unlock()

	s.data[key], s.modified[key] = []byte("wrapped"), testNow().Add(-age)

	return key
}

// count returns the number of stored item key blobs of ns.
func (s *blobStore) count(ns namespace.ID) int {
	s.mu.Lock()
	defer s.mu.Unlock()

	n := 0

	for key := range s.data {
		if strings.HasPrefix(key.String(), "namespaces/"+string(ns)+"/") {
			n++
		}
	}

	return n
}

// recordsFunc is a secret.ItemKeyBlobRecords.
type recordsFunc func(ns namespace.ID, blobs []secret.ItemKeyBlob) ([]secret.ItemKeyBlob, error)

func (f recordsFunc) UnnamedItemKeyBlobs(
	_ context.Context, ns namespace.ID, blobs []secret.ItemKeyBlob,
) ([]secret.ItemKeyBlob, error) {
	return f(ns, blobs)
}

// noRecord answers that no blob has a record.
func noRecord(_ namespace.ID, blobs []secret.ItemKeyBlob) ([]secret.ItemKeyBlob, error) {
	return blobs, nil
}

// entryLog is the audit store of the tests. fail, when set, answers for an entry.
// onEntry, when set, runs before each entry.
type entryLog struct {
	fail    func(audit.Entry) error
	onEntry func(ctx context.Context)
	entries []audit.Entry
	fences  []namespace.Fence
}

func (l *entryLog) Append(ctx context.Context, f namespace.Fence, e audit.Entry) (audit.Entry, error) {
	if l.onEntry != nil {
		l.onEntry(ctx)
	}

	if err := ctx.Err(); err != nil {
		return e, fmt.Errorf("append: %w", err)
	}

	if l.fail != nil {
		if err := l.fail(e); err != nil {
			return e, err
		}
	}

	l.entries, l.fences = append(l.entries, e), append(l.fences, f)

	return e, nil
}

// reasons returns the reason of each entry.
func (l *entryLog) reasons() []string {
	out := make([]string, 0, len(l.entries))
	for i := range l.entries {
		out = append(out, l.entries[i].Reason)
	}

	return out
}

// namespaceList is the namespaces of the server. home, when set, answers for the
// read of one namespace in place of list.
type namespaceList struct {
	err  error
	home func(name namespace.Name) (namespace.Namespace, error)
	list []namespace.Namespace
}

func (n namespaceList) WritableHere(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	if n.home != nil {
		return n.home(name)
	}

	return n.find(name)
}

func (n namespaceList) List(context.Context) ([]namespace.Namespace, error) { return n.list, n.err }

func (n namespaceList) find(name namespace.Name) (namespace.Namespace, error) {
	for _, ns := range n.list {
		if ns.Name == name {
			return ns, nil
		}
	}

	return testNamespace("", ""), namespace.ErrNotFound
}

// testNamespaces returns the namespaces acme and other. home is the field of
// namespaceList.
func testNamespaces(home func(name namespace.Name) (namespace.Namespace, error)) namespaceList {
	return namespaceList{
		err: nil, home: home,
		list: []namespace.Namespace{testNamespace(acme, "acme"), testNamespace(other, "other")},
	}
}

// databaseClock is the clock of the database.
type databaseClock struct {
	err error
	now time.Time
}

func (c databaseClock) DatabaseNow(context.Context) (time.Time, error) { return c.now, c.err }

// authorizer allows the cleanup in each namespace but the denied one, for which it
// answers err.
type authorizer struct {
	identity.Authorizer

	err    error
	denied namespace.Name
}

func (a authorizer) Authorize(
	_ context.Context, p identity.Principal, action identity.Action, object identity.Object,
) error {
	if p.Subject != "housekeeping:item-key-cleanup" || action != identity.ActionNamespaceCleanUpItemKeys {
		return identity.ErrDenied
	}

	if object == identity.NamespaceObject(a.denied) {
		return a.err
	}

	return nil
}

// refusals records no refusal: the tests of package secret cover them.
type refusals struct{}

// rig is a cleanup over fakes, with the namespaces acme and other.
type rig struct {
	store   *blobStore
	entries *entryLog
	leases  *blobguardtest.Leases
	logs    *bytes.Buffer
	cfg     itemkeycleanup.Config
}

func newRig(t *testing.T) *rig {
	t.Helper()

	store := &blobStore{
		data:     map[blob.Key][]byte{},
		modified: map[blob.Key]time.Time{},
		onDelete: nil,
		clock:    testNow(),
		mu:       sync.Mutex{},
	}

	blobs, err := secret.NewItemKeyBlobs(store, refusals{}, refusals{})
	if err != nil {
		t.Fatalf("new blobs: %v", err)
	}

	purpose, ok := principal.HousekeepingPurposeNamed("item-key-cleanup")
	if !ok {
		t.Fatal("the purpose item-key-cleanup is missing")
	}

	entries := &entryLog{fail: nil, onEntry: nil, entries: nil, fences: nil}
	leases := blobguardtest.NewLeases(testNow)
	logs := &bytes.Buffer{}

	cfg := itemkeycleanup.Config{
		Blobs:        blobs,
		Records:      recordsFunc(noRecord),
		Namespaces:   testNamespaces(nil),
		Guard:        leases,
		Entries:      entries,
		Principal:    principal.Housekeeping(purpose),
		Authorizer:   authorizer{Authorizer: nil, err: nil, denied: ""},
		Logger:       slog.New(slog.NewTextHandler(logs, nil)),
		Now:          testNow,
		Clock:        databaseClock{err: nil, now: testNow()},
		OnDeleteWait: nil,
	}

	return &rig{store: store, entries: entries, leases: leases, logs: logs, cfg: cfg}
}

// run runs the cleanup one time and returns its result.
func (r *rig) run(t *testing.T) itemkeycleanup.Result {
	t.Helper()

	res, err := r.cleaner(t).Run(t.Context())
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	return res
}

func (r *rig) cleaner(t *testing.T) *itemkeycleanup.Cleaner {
	t.Helper()

	c, err := itemkeycleanup.New(&r.cfg)
	if err != nil {
		t.Fatalf("new cleaner: %v", err)
	}

	return c
}

func (refusals) RecordOutOfScope(context.Context, namespace.ID, string, scopeaudit.Where) error {
	return nil
}
func (refusals) RecordMismatch(context.Context, namespace.ID, string) error      { return nil }
func (refusals) RecordInvalidRecord(context.Context, namespace.ID, string) error { return nil }

func testNamespace(id namespace.ID, name namespace.Name) namespace.Namespace {
	return namespace.Namespace{
		CreatedAt: testNow(), ID: id, Name: name, PrimaryInstallation: "main",
		Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 3,
	}
}
