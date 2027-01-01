package uploadstage_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/uploadstage"
	"opendustpan.org/opendustpan/pkg/blob"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/secret/secrettest"
)

const canary = "private-plan-canary"

var (
	errDependency = errors.New(canary)
	errMetadata   = errors.New("returned sealed metadata on failure")
)

func exact(got, want error) bool {
	return got != nil && want != nil && errors.Is(got, want) && got.Error() == want.Error() && errors.Unwrap(got) == nil
}

func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T) (*secrettest.SealerRig, *sqlite.Store) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stage.db")
	db, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { requireOK(t, db.Close()) })
	files, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { requireOK(t, files.Close()) })
	return secrettest.NewSealerRig(t, newSeedStore(t, db, path), files), db
}

func attempt(t *testing.T, r *secrettest.SealerRig, store blob.Store) uploadstage.Attempt {
	t.Helper()
	a, err := uploadstage.NewAttempt(
		store,
		r.Acme,
		history.Unit{Namespace: r.Acme.Name, Tool: "opentofu", ID: "ws-example"},
	)
	if err != nil {
		t.Fatal(err)
	}
	secrettest.StoreNewKey(t, r.Index, r.Sealer, a.Ref(), r.Acme)
	return a
}

func seal(t *testing.T, r *secrettest.SealerRig, a uploadstage.Attempt, key blob.Key, part string) []byte {
	t.Helper()
	rd, err := r.Sealer.SealContent(t.Context(), a.Ref(), []byte(key.String()), strings.NewReader(part))
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(rd)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 {
		t.Fatal("empty sealed object")
	}
	if bytes.Contains(data, []byte(canary)) {
		t.Fatal("plaintext in staged object")
	}
	return data
}

func measure(s string) uploadstage.Measurement {
	return uploadstage.Measurement{Size: int64(len(s)), SHA256: sha256.Sum256([]byte(s))}
}

// refusal accepts only an error with no sealed metadata.
func refusal(got uploadstage.VerifiedParts, err error) error {
	if got != (uploadstage.VerifiedParts{}) {
		return errMetadata
	}
	return err
}

func TestUploadPartsReadback(t *testing.T) {
	t.Parallel()
	r, db := fixture(t)
	store := new(reads)
	store.Store = r.Blobs
	a := attempt(t, r, store)
	d, p := a.DisplayKey(), a.ApplyKey()
	display, apply := canary, strings.Repeat(canary, 8192)
	sealedDisplay, sealedApply := seal(t, r, a, d, display), seal(t, r, a, p, apply)
	requireOK(t, r.Blobs.Put(t.Context(), d, bytes.NewReader(sealedDisplay)))
	requireOK(t, r.Blobs.Put(t.Context(), p, bytes.NewReader(sealedApply)))
	first, second := measure(display), measure(apply)
	got, err := a.Verify(t.Context(), db, r.Sealer, first, second)
	requireOK(t, err)
	partsRead, err := got.For(a)
	requireOK(t, err)
	wantParts := uploadstage.Parts{
		Display: uploadstage.Part{Key: d, Plain: first, Stored: blob.DigestBytes(sealedDisplay)},
		Apply:   uploadstage.Part{Key: p, Plain: second, Stored: blob.DigestBytes(sealedApply)},
	}
	if partsRead != wantParts {
		t.Error("wrong object key, plaintext measurement or sealed digest")
	}
	if len(store.keys) != 2 || store.keys[0] != d || store.keys[1] != p || store.closed != 2 {
		t.Error("expected one read and close per part")
	}
	for i := range 2 {
		for _, change := range []string{"short", "long", "digest", "empty", "above", "negative", "prefix"} {
			parts := [2]uploadstage.Measurement{first, second}
			want := changeMeasurement(t, &parts[i], change)
			if refused := refusal(a.Verify(t.Context(), db, r.Sealer, parts[0], parts[1])); !exact(refused, want) {
				t.Errorf("part %d %s: wrong refusal", i, change)
			}
		}
	}
}

func changeMeasurement(t *testing.T, m *uploadstage.Measurement, change string) error {
	t.Helper()
	want := uploadstage.ErrMismatch
	switch change {
	case "short":
		m.Size--
	case "long":
		m.Size++
	case "digest":
		m.SHA256[0] ^= 1
	case "empty":
		m.Size = 0
		want = uploadstage.ErrInvalid
	case "above":
		m.Size = job.MaxPlanPart + 1
		want = uploadstage.ErrInvalid
	case "negative":
		m.Size = -1
		want = uploadstage.ErrInvalid
	case "prefix":
		*m = measure(canary[:1])
	default:
		t.Fatal("unknown case")
	}
	return want
}

func TestUploadPartsBinding(t *testing.T) {
	t.Parallel()
	r, db := fixture(t)
	for _, change := range []string{"swap", "item", "binding", "alter", "truncate", "extend", "missing"} {
		checkBinding(t, r, db, change)
	}
}

func checkBinding(t *testing.T, r *secrettest.SealerRig, db *sqlite.Store, change string) {
	t.Helper()
	m := measure(canary)
	a := attempt(t, r, r.Blobs)
	d, p := a.DisplayKey(), a.ApplyKey()
	first, second := seal(t, r, a, d, canary), seal(t, r, a, p, canary)
	switch change {
	case "swap":
		first, second = second, first
	case "item":
		second = seal(t, r, attempt(t, r, r.Blobs), p, canary)
	case "binding":
		other := attempt(t, r, r.Blobs).ApplyKey()
		second = seal(t, r, a, other, canary)
	case "alter":
		second[len(second)-1] ^= 1
	case "truncate":
		second = second[:len(second)-1]
	case "extend":
		second = append(second, 0)
	case "missing":
		second = nil
	default:
		t.Fatal("unknown case")
	}
	requireOK(t, r.Blobs.Put(t.Context(), d, bytes.NewReader(first)))
	if second != nil {
		requireOK(t, r.Blobs.Put(t.Context(), p, bytes.NewReader(second)))
	}
	requireReadError(t, change, refusal(a.Verify(t.Context(), db, r.Sealer, m, m)))
}

func requireReadError(t *testing.T, change string, err error) {
	t.Helper()
	if !exact(err, uploadstage.ErrRead) {
		t.Errorf("%s: wrong refusal", change)
	}
}

type lookup struct {
	ns    namespace.Namespace
	err   error
	calls int
}

func (l *lookup) GetNamespace(context.Context, namespace.Name) (namespace.Namespace, error) {
	l.calls++
	return l.ns, l.err
}

type reads struct {
	blob.Store

	keys   []blob.Key
	fault  string
	closed int
}

func (s *reads) Put(context.Context, blob.Key, io.Reader) error {
	panic("unexpected blob write")
}

func (s *reads) Delete(context.Context, blob.Key) error {
	panic("unexpected blob deletion")
}

func (s *reads) Get(ctx context.Context, key blob.Key) (io.ReadCloser, error) {
	s.keys = append(s.keys, key)
	rc, err := s.Store.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	fault := s.fault
	if fault == "second" && len(s.keys) == 2 {
		fault = "close"
	}
	return &stream{ReadCloser: rc, fault: fault, closed: &s.closed, total: 0}, nil
}

type stream struct {
	io.ReadCloser

	fault  string
	closed *int
	total  int64
}

func (s *stream) Read(p []byte) (int, error) {
	n, err := s.ReadCloser.Read(p)
	s.total += int64(n)
	if s.fault == "read" && n > 0 {
		return n, errDependency
	}
	if s.fault == "end" && errors.Is(err, io.EOF) {
		return n, errDependency
	}
	if s.fault == "wrapped end" && errors.Is(err, io.EOF) {
		return n, fmt.Errorf("%s: %w", canary, io.EOF)
	}
	if errors.Is(err, io.EOF) {
		return n, io.EOF
	}
	if err != nil {
		return n, errDependency
	}
	return n, nil
}

func (s *stream) Close() error {
	*s.closed++
	err := s.ReadCloser.Close()
	if err != nil || s.fault == "close" {
		return errDependency
	}
	return nil
}

// shortOpener returns matching plaintext after reading only a sealed prefix.
type shortOpener struct {
	secret.ItemSealer
}

func (shortOpener) OpenContent(
	_ context.Context, _ secret.ItemRef, _ []byte, rd io.Reader,
) (io.ReadCloser, error) {
	if _, err := io.CopyN(io.Discard, rd, 1); err != nil {
		return nil, errDependency
	}
	return io.NopCloser(strings.NewReader(canary)), nil
}

type opener struct {
	secret.ItemSealer

	fault  string
	closed int
	last   *stream
}

func (s *opener) OpenContent(
	ctx context.Context,
	ref secret.ItemRef,
	binding []byte,
	rd io.Reader,
) (io.ReadCloser, error) {
	rc, err := s.ItemSealer.OpenContent(ctx, ref, binding, rd)
	if err != nil {
		return nil, err
	}
	s.last = &stream{ReadCloser: rc, fault: s.fault, closed: &s.closed, total: 0}
	return s.last, nil
}

func TestUploadPartsFailures(t *testing.T) {
	t.Parallel()
	r, db := fixture(t)
	store := new(reads)
	store.Store = r.Blobs
	a := attempt(t, r, store)
	d, p := a.DisplayKey(), a.ApplyKey()
	for _, key := range []blob.Key{d, p} {
		requireOK(t, r.Blobs.Put(t.Context(), key, bytes.NewReader(seal(t, r, a, key, canary))))
	}
	m := measure(canary)
	for _, fault := range []string{"close", "read", "end"} {
		for i := range 2 {
			store.keys, store.closed, store.fault = nil, 0, ""
			s := new(opener)
			s.ItemSealer = r.Sealer
			if i == 0 {
				store.fault = fault
			} else {
				s.fault = fault
			}
			err := refusal(a.Verify(t.Context(), db, s, m, m))
			if !exact(err, uploadstage.ErrRead) || store.closed != 1 || s.closed != 1 || len(store.keys) != 1 {
				t.Errorf("%s layer %d: expected refusal and both closes before second read", fault, i)
			}
		}
	}
	// A store that wraps the end of the object did not prove that it is the end.
	store.fault = "wrapped end"
	requireReadError(t, "wrapped end", refusal(a.Verify(t.Context(), db, r.Sealer, m, m)))
	store.fault = ""
	requireReadError(t, "sealed prefix", refusal(a.Verify(t.Context(), db, shortOpener{ItemSealer: r.Sealer}, m, m)))
	checkOpenAndLimit(t, store, a, db, r)
}

func checkOpenAndLimit(
	t *testing.T,
	store *reads,
	a uploadstage.Attempt,
	db *sqlite.Store,
	r *secrettest.SealerRig,
) {
	t.Helper()
	m := measure(canary)
	store.keys, store.closed, store.fault = nil, 0, "second"
	secondErr := refusal(a.Verify(t.Context(), db, r.Sealer, m, m))
	if !exact(secondErr, uploadstage.ErrRead) || store.closed != 2 {
		t.Error("second close failure")
	}
	store.fault = ""
	store.closed = 0
	openErr := refusal(a.Verify(t.Context(), db, r.Unkeyed, m, m))
	if !exact(openErr, uploadstage.ErrRead) || store.closed != 1 {
		t.Error("open failure did not close blob")
	}
	s := new(opener)
	s.ItemSealer = r.Sealer
	err := refusal(a.Verify(t.Context(), db, s, measure(canary[:1]), m))
	if !exact(err, uploadstage.ErrMismatch) || s.last.total != 2 {
		t.Error("expected one probe byte")
	}
}

func TestUploadPartsPreflight(t *testing.T) {
	t.Parallel()
	r, _ := fixture(t)
	store := new(reads)
	store.Store = r.Blobs
	a := attempt(t, r, store)
	m := measure(canary)
	l := new(lookup)
	l.ns = r.Acme
	if !exact(refusal(a.Verify(t.Context(), nil, r.Sealer, m, m)), uploadstage.ErrRead) ||
		!exact(refusal(a.Verify(t.Context(), l, nil, m, m)), uploadstage.ErrRead) {
		t.Error("absent dependency")
	}
	var zero uploadstage.Attempt
	if !exact(refusal(zero.Verify(t.Context(), l, r.Sealer, m, m)), uploadstage.ErrInvalid) {
		t.Error("zero attempt")
	}
	if !exact(refusal(a.Verify(t.Context(), l, r.Sealer, m, measure(""))), uploadstage.ErrInvalid) || l.calls != 0 {
		t.Error("lookup before validation")
	}
	l.err = errDependency
	if !exact(refusal(a.Verify(t.Context(), l, r.Sealer, m, m)), uploadstage.ErrRead) {
		t.Error("lookup failure")
	}
	l.err = namespace.ErrNotFound
	if !exact(refusal(a.Verify(t.Context(), l, r.Sealer, m, m)), namespace.ErrFenced) {
		t.Error("namespace that is gone")
	}
	if len(store.keys) != 0 {
		t.Error("protected read before validation")
	}
}

// canceling cancels the context during the first or the last read of the apply
// part, and counts the bytes of that part.
type canceling struct {
	blob.Store

	apply  blob.Key
	last   bool
	cancel context.CancelFunc
	total  int
}

func (s *canceling) Get(ctx context.Context, key blob.Key) (io.ReadCloser, error) {
	rc, err := s.Store.Get(ctx, key)
	if err != nil || key != s.apply {
		return rc, err
	}
	return &cancelingReader{ReadCloser: rc, store: s}, nil
}

type cancelingReader struct {
	io.ReadCloser

	store *canceling
}

func (r *cancelingReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	r.store.total += n
	if !r.store.last || errors.Is(err, io.EOF) {
		r.store.cancel()
	}
	if errors.Is(err, io.EOF) {
		return n, io.EOF
	}
	if err != nil {
		return n, errDependency
	}
	return n, nil
}

// TestUploadPartsCancel refuses a canceled attempt whose bytes are all right.
func TestUploadPartsCancel(t *testing.T) {
	t.Parallel()
	r, db := fixture(t)
	apply := strings.Repeat(canary, 65536)
	for _, last := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		store := new(canceling)
		store.Store, store.last, store.cancel = r.Blobs, last, cancel
		a := attempt(t, r, store)
		store.apply = a.ApplyKey()
		requireOK(t, r.Blobs.Put(t.Context(), a.DisplayKey(), bytes.NewReader(seal(t, r, a, a.DisplayKey(), canary))))
		requireOK(t, r.Blobs.Put(t.Context(), a.ApplyKey(), bytes.NewReader(seal(t, r, a, a.ApplyKey(), apply))))
		err := refusal(a.Verify(ctx, db, r.Sealer, measure(canary), measure(apply)))
		if !exact(err, uploadstage.ErrRead) {
			t.Errorf("cancel in the last read %v: accepted or wrong refusal", last)
		}
		if read := store.total >= len(apply); read != last {
			t.Errorf("cancel in the last read %v: read %d of %d bytes", last, store.total, len(apply))
		}
		cancel()
	}
}

func TestUploadPartsFence(t *testing.T) {
	t.Parallel()
	r, _ := fixture(t)
	store := new(reads)
	store.Store = r.Blobs
	a := attempt(t, r, store)
	m := measure(canary)
	l := new(lookup)
	for _, field := range []string{"id", "name", "version"} {
		l.ns = r.Acme
		switch field {
		case "id":
			l.ns.ID = r.Other.ID
		case "name":
			l.ns.Name = r.Other.Name
		case "version":
			l.ns.FailoverVersion++
		default:
			t.Fatal("unknown case")
		}
		if !exact(refusal(a.Verify(t.Context(), l, r.Sealer, m, m)), namespace.ErrFenced) {
			t.Errorf("accepted changed %s", field)
		}
	}
	if len(store.keys) != 0 {
		t.Error("protected read before validation")
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestUploadPartsLimit(t *testing.T) {
	t.Parallel()
	r, db := fixture(t)
	a := attempt(t, r, r.Blobs)
	d, p := a.DisplayKey(), a.ApplyKey()
	requireOK(t, r.Blobs.Put(t.Context(), d, bytes.NewReader(seal(t, r, a, d, "x"))))
	sum := sha256.New()
	body := io.TeeReader(io.LimitReader(zeros{}, job.MaxPlanPart), sum)
	rd, err := r.Sealer.SealContent(t.Context(), a.Ref(), []byte(p.String()), body)
	if err != nil {
		t.Fatal(err)
	}
	requireOK(t, r.Blobs.Put(t.Context(), p, rd))
	maximum := uploadstage.Measurement{Size: job.MaxPlanPart, SHA256: [sha256.Size]byte(sum.Sum(nil))}
	_, verifyErr := a.Verify(t.Context(), db, r.Sealer, measure("x"), maximum)
	requireOK(t, verifyErr)
}

func TestUploadPartsIdentity(t *testing.T) {
	t.Parallel()
	r, _ := fixture(t)
	unit := history.Unit{Namespace: r.Acme.Name, Tool: "opentofu", ID: "ws-example"}
	if _, err := uploadstage.NewAttempt(nil, r.Acme, unit); !exact(err, uploadstage.ErrInvalid) {
		t.Error("missing store")
	}
	if _, err := uploadstage.NewAttempt(r.Blobs, r.Other, unit); !exact(err, uploadstage.ErrInvalid) {
		t.Error("foreign unit")
	}
	unit.Tool = ""
	if _, err := uploadstage.NewAttempt(r.Blobs, r.Acme, unit); !exact(err, uploadstage.ErrInvalid) {
		t.Error("missing tool")
	}
	unit.Tool = "pulumi"
	if _, err := uploadstage.NewAttempt(r.Blobs, r.Acme, unit); !exact(err, uploadstage.ErrInvalid) {
		t.Error("unit of another tool")
	}
	unit.Tool = "opentofu"
	unit.ID = "../escape"
	if _, err := uploadstage.NewAttempt(r.Blobs, r.Acme, unit); !exact(err, uploadstage.ErrInvalid) {
		t.Error("invalid unit")
	}
}

func TestUploadPartsKeys(t *testing.T) {
	t.Parallel()
	r, _ := fixture(t)
	a, b := attempt(t, r, r.Blobs), attempt(t, r, r.Blobs)
	if a.Ref() == b.Ref() || a.DisplayKey() == b.DisplayKey() || a.ApplyKey() == b.ApplyKey() {
		t.Error("shared attempt identity")
	}
	if a.Ref().Kind != secret.ItemKindPlan {
		t.Error("the item is not a plan")
	}
	scoped, err := blob.NewScoped(r.Blobs, r.Acme.ID)
	if err != nil {
		t.Fatal(err)
	}
	for key, kind := range map[blob.Key]string{a.DisplayKey(): string(job.OutputPlanDisplay), a.ApplyKey(): string(job.OutputPlanApply)} {
		want, keyErr := scoped.Key("upload/" + a.Ref().Item + "/" + kind)
		requireOK(t, keyErr)
		if key != want {
			t.Error("wrong namespace, attempt or part")
		}
	}
}

// afterRead simulates failover or cancellation when the store closes a part.
type afterRead struct {
	store  *reads
	ns     namespace.Namespace
	after  int
	cancel context.CancelFunc
}

func (l afterRead) GetNamespace(context.Context, namespace.Name) (namespace.Namespace, error) {
	if l.store.closed >= l.after {
		if l.cancel != nil {
			l.cancel()
			return l.ns, nil
		}
		l.ns.FailoverVersion++
	}
	return l.ns, nil
}

func TestUploadPartsFenceDuringRead(t *testing.T) {
	t.Parallel()
	r, _ := fixture(t)
	store := new(reads)
	store.Store = r.Blobs
	a := attempt(t, r, store)
	for _, key := range []blob.Key{a.DisplayKey(), a.ApplyKey()} {
		requireOK(t, r.Blobs.Put(t.Context(), key, bytes.NewReader(seal(t, r, a, key, canary))))
	}
	for _, after := range []int{1, 2} {
		store.keys, store.closed = nil, 0
		l := afterRead{store: store, ns: r.Acme, after: after, cancel: nil}
		err := refusal(a.Verify(t.Context(), l, r.Sealer, measure(canary), measure(canary)))
		if !exact(err, namespace.ErrFenced) || store.closed != after || len(store.keys) != after {
			t.Errorf("failover after part %d: error %v, reads %d, closes %d", after, err, len(store.keys), store.closed)
		}
	}
	store.keys, store.closed = nil, 0
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	l := afterRead{store: store, ns: r.Acme, after: 2, cancel: cancel}
	if err := refusal(a.Verify(ctx, l, r.Sealer, measure(canary), measure(canary))); !exact(err, uploadstage.ErrRead) {
		t.Error("accepted cancellation during the final namespace lookup")
	}
}

func TestUploadPartsAttemptBinding(t *testing.T) {
	t.Parallel()
	r, db := fixture(t)
	a := attempt(t, r, r.Blobs)
	other := attempt(t, r, r.Blobs)
	for _, key := range []blob.Key{a.DisplayKey(), a.ApplyKey()} {
		requireOK(t, r.Blobs.Put(t.Context(), key, bytes.NewReader(seal(t, r, a, key, canary))))
	}
	got, err := a.Verify(t.Context(), db, r.Sealer, measure(canary), measure(canary))
	requireOK(t, err)
	var empty uploadstage.VerifiedParts
	var absent uploadstage.Attempt
	refuse := func(v uploadstage.VerifiedParts, target uploadstage.Attempt) {
		t.Helper()
		var zero uploadstage.Parts
		parts, bindErr := v.For(target)
		if !exact(bindErr, uploadstage.ErrInvalid) || parts != zero {
			t.Error("expected refusal with no part metadata")
		}
	}
	refuse(got, other)
	refuse(empty, a)
	refuse(empty, absent)
}
