package storetest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
)

const (
	streamLimit            = 8
	seedFirst         byte = 1
	seedSecond        byte = 2
	streamEpochMillis      = 1_700_000_000_000
)

type streamStore interface {
	BeginStream(ctx context.Context, ref idempotency.Ref, in codec.Stream) (idempotency.Result, error)
}

func epoch() time.Time { return time.UnixMilli(streamEpochMillis).UTC() }

func ref(key string) idempotency.Ref {
	return idempotency.Ref{
		Principal: "alice",
		Method:    "POST",
		Path:      "/api/dustpan/v1/namespaces/dev/profiles",
		Key:       idempotency.Key(key),
	}
}

func answer() idempotency.Answer {
	const created = 201
	return idempotency.Answer{Status: created, Headers: map[string]string{"Etag": `"1"`}, Body: []byte(`{"id":"p1"}`)}
}

func checkBuffered(t *testing.T, s idempotency.Store, r idempotency.Ref, material string, want idempotency.Outcome) {
	t.Helper()
	got, err := s.Begin(t.Context(), r, []byte(material), epoch())
	if err != nil || got.Outcome != want || (want == idempotency.Started && got.Token == "") {
		t.Fatalf("buffered outcome %d, want %d, error %v", got.Outcome, want, err)
	}
}

var errReaderCanary = errors.New("reader canary")

func requireType[T any](t *testing.T, value any) T {
	t.Helper()
	v, ok := value.(T)
	if !ok {
		t.Fatal("missing streaming fixture")
	}
	return v
}

type streamChecks struct {
	streamStore
}

func streamPort(t *testing.T, s idempotency.Store) streamChecks {
	t.Helper()
	return streamChecks{streamStore: requireType[streamStore](t, s)}
}

func stream(body string) codec.Stream {
	return codec.Stream{Body: bytes.NewBufferString(body), Limit: streamLimit, Now: epoch}
}

func (s streamChecks) check(
	t *testing.T,
	r idempotency.Ref,
	in codec.Stream,
	want idempotency.Outcome,
	failure error,
) string {
	t.Helper()
	got, err := s.BeginStream(t.Context(), r, in)
	var expected idempotency.Result
	expected.Outcome = want
	if want == idempotency.Started {
		if got.Token == "" {
			t.Fatal("missing token")
		}
		expected.Token = got.Token
	}
	if !errors.Is(err, failure) || !reflect.DeepEqual(got, expected) {
		t.Fatalf("outcome %d, want %d, unexpected error or metadata: %v", got.Outcome, want, err)
	}
	return got.Token
}

// RunStream checks the optional streaming port on the same database as Begin.
func RunStream(t *testing.T, newDB idempotencytest.SealedFactory) {
	t.Helper()
	streamGuards(t, newDB)
	for name, run := range map[string]func(*testing.T, idempotencytest.SealedDB){
		"simultaneous": streamSimultaneous, "expired replay": streamExpiredReplay,
		"key read": streamKeyRead, "rollback": streamRollback, "premature": streamPremature,
		"retry": streamRetry, "replacement": streamReplacement, "rotation": streamRotation, "limits": streamLimits,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, newDB(t))
		})
	}
}

func streamRetry(t *testing.T, d idempotencytest.SealedDB) {
	t.Helper()
	s := d.Open(t, idempotencytest.TestWrapper(t, seedFirst))
	st := streamPort(t, s)
	r := ref("retry")
	in := stream("canary12")
	first := in.Body
	in.Body = onRead(func() {
		other := stream("different")
		st.check(t, r, other, idempotency.InProgress, nil)
		if requireType[*bytes.Buffer](t, other.Body).Len() != len("different") || len(d.RawFingerprint(t)) != 0 {
			t.Fatal("read or attached before ownership")
		}
	}, first)
	token := st.check(t, r, in, idempotency.Started, nil)
	st.check(t, r, stream("changed"), idempotency.InProgress, nil)
	checkBuffered(t, s, r, "canary12", idempotency.InProgress)
	if err := s.Complete(t.Context(), r, token, answer()); err != nil {
		t.Fatal(err)
	}
	st.check(t, r, stream("canary13"), idempotency.Reused, nil)
	st.check(t, r, stream("canary12"), idempotency.Replayed, nil)
	for _, other := range []idempotency.Ref{
		{Principal: "bob", Method: r.Method, Path: r.Path, Key: r.Key},
		{Principal: r.Principal, Method: "PUT", Path: r.Path, Key: r.Key},
		{Principal: r.Principal, Method: r.Method, Path: "/other", Key: r.Key},
		ref("another"),
	} {
		st.check(t, other, stream("changed"), idempotency.Started, nil)
	}
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

func onRead(fn func(), body io.Reader) io.Reader {
	return io.MultiReader(readFunc(func([]byte) (int, error) { fn(); return 0, io.EOF }), body)
}

func streamReplacement(t *testing.T, d idempotencytest.SealedDB) {
	t.Helper()
	s := d.Open(t, idempotencytest.TestWrapper(t, seedFirst))
	st := streamPort(t, s)
	now := epoch()
	in := stream("old")
	in.Now = func() time.Time { return now }
	in.Body = onRead(func() { now = now.Add(idempotency.PendingTTL + time.Millisecond) }, in.Body)
	st.check(t, ref("expire"), in, 0, idempotency.ErrLost)
	if len(d.RawFingerprint(t)) != 0 {
		t.Fatal("expired owner attached")
	}
	r := ref("replace")
	in = stream("old")
	in.Body = onRead(func() {
		next := stream("new")
		next.Now = func() time.Time { return now }
		st.check(t, r, next, idempotency.Started, nil)
	}, in.Body)
	st.check(t, r, in, 0, idempotency.ErrLost)
	got, err := s.Begin(t.Context(), r, []byte("new"), now)
	if err != nil || got.Outcome != idempotency.InProgress {
		t.Fatal("replacement fingerprint changed")
	}
}

func streamRotation(t *testing.T, d idempotencytest.SealedDB) {
	t.Helper()
	ss := d.OpenMany(t, idempotencytest.TestWrapper(t, seedFirst), idempotencytest.TestWrapper(t, seedSecond))
	r := ref("rotate")
	in := stream("old")
	in.Body = onRead(func() { checkBuffered(t, ss[1], r, "rotated", idempotency.Started) }, in.Body)
	streamPort(t, ss[0]).check(t, r, in, 0, idempotency.ErrLost)
	checkBuffered(t, ss[1], r, "rotated", idempotency.InProgress)
}

func streamLimits(t *testing.T, d idempotencytest.SealedDB) {
	t.Helper()
	s := streamPort(t, d.Open(t, idempotencytest.TestWrapper(t, seedFirst)))
	in := stream("0123456789")
	s.check(t, ref(""), in, 0, idempotency.ErrInvalidKey)
	invalid := in
	invalid.Limit = 0
	s.check(t, ref("zero"), invalid, 0, idempotency.ErrInvalid)
	const tooLarge = 536870993
	invalid.Limit = tooLarge
	s.check(t, ref("overflow"), invalid, 0, idempotency.ErrInvalid)
	invalid = in
	invalid.Body = nil
	s.check(t, ref("nil"), invalid, 0, idempotency.ErrInvalid)
	if d.RecordCount(t) != 0 {
		t.Fatal("invalid key reserved")
	}
	s.check(t, ref("limit"), in, 0, codec.ErrStreamLimit)
	if requireType[*bytes.Buffer](t, in.Body).Len() != 1 || len(d.RawFingerprint(t)) != 0 {
		t.Fatal("bad probe or attached prefix")
	}
	in.Body = readFunc(func([]byte) (int, error) { return 0, errReaderCanary })
	s.check(t, ref("read"), in, 0, codec.ErrStreamRead)
}

type streamFixture interface {
	idempotencytest.SealedDB
	ChangeRows(t *testing.T, query string)
	FailAttach(t *testing.T)
}

func streamRollback(t *testing.T, d idempotencytest.SealedDB) {
	t.Helper()
	db := requireType[streamFixture](t, d)
	s := db.Open(t, idempotencytest.TestWrapper(t, seedFirst))
	db.FailAttach(t)
	got, err := streamPort(t, s).BeginStream(t.Context(), ref("fault"), stream("canary"))
	if err == nil || !reflect.ValueOf(got).IsZero() || len(db.RawFingerprint(t)) != 0 {
		t.Fatal("failed attachment exposed a result or persisted the fingerprint")
	}
}

func streamGuards(t *testing.T, newDB idempotencytest.SealedFactory) {
	t.Helper()
	for name, query := range map[string]string{
		"owner":       "UPDATE idempotency_records SET token='another'",
		"principal":   "UPDATE idempotency_records SET principal='another'",
		"path":        "UPDATE idempotency_records SET path='/elsewhere'",
		"method":      "UPDATE idempotency_records SET method='PUT'",
		"key":         "UPDATE idempotency_records SET idem_key='another'",
		"completed":   "UPDATE idempotency_records SET status=201",
		"attached":    "UPDATE idempotency_records SET fingerprint=(SELECT wrapped_key FROM idempotency_server_key)",
		"changed key": "UPDATE idempotency_server_key SET wrapped_key=(SELECT fingerprint FROM idempotency_records)",
		"server key":  "DELETE FROM idempotency_server_key",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := requireType[streamFixture](t, newDB(t))
			s := db.Open(t, idempotencytest.TestWrapper(t, seedFirst))
			in := stream("canary")
			var saved []byte
			in.Body = onRead(func() {
				db.ChangeRows(t, query)
				saved = db.RawFingerprint(t)
			}, in.Body)
			streamPort(t, s).check(t, ref("guard"), in, 0, idempotency.ErrLost)
			if !bytes.Equal(saved, db.RawFingerprint(t)) {
				t.Fatal("changed a foreign record")
			}
		})
	}
}

func streamPremature(t *testing.T, d idempotencytest.SealedDB) {
	t.Helper()
	s := d.Open(t, idempotencytest.TestWrapper(t, seedFirst))
	r := ref("early")
	in := stream("canary")
	in.Body = onRead(func() {
		requireType[streamFixture](t, d).ChangeRows(t, "UPDATE idempotency_records SET token='restored'")
		if err := s.Complete(t.Context(), r, "restored", answer()); !errors.Is(err, idempotency.ErrLost) {
			t.Fatal("completed before attachment")
		}
	}, in.Body)
	streamPort(t, s).check(t, r, in, 0, idempotency.ErrLost)
}

func streamSimultaneous(t *testing.T, d idempotencytest.SealedDB) {
	t.Helper()
	stores := d.OpenMany(t, idempotencytest.TestWrapper(t, seedFirst), idempotencytest.TestWrapper(t, seedFirst))
	start := make(chan struct{})
	var group sync.WaitGroup
	type attempt struct {
		result idempotency.Result
		err    error
		body   *bytes.Buffer
	}
	attempts := make([]attempt, len(stores))
	for index, s := range stores {
		port := streamPort(t, s)
		group.Go(func() {
			<-start
			a := &attempts[index]
			a.body = bytes.NewBufferString("canary")
			in := codec.Stream{Body: a.body, Limit: streamLimit, Now: epoch}
			a.result, a.err = port.BeginStream(t.Context(), ref("race"), in)
		})
	}
	close(start)
	group.Wait()
	winners := 0
	for _, a := range attempts {
		if a.err != nil {
			t.Fatal(a.err)
		}
		if a.result.Outcome == idempotency.Started && a.result.Token != "" && a.body.Len() == 0 {
			winners++
		} else if a.result.Outcome != idempotency.InProgress || a.result.Token != "" || a.body.Len() != len("canary") {
			t.Fatal("unexpected competing result or body read")
		}
	}
	if winners != 1 {
		t.Fatal("expected one reservation")
	}
}

func streamExpiredReplay(t *testing.T, d idempotencytest.SealedDB) {
	t.Helper()
	s := d.Open(t, idempotencytest.TestWrapper(t, seedFirst))
	r := ref("expired")
	port := streamPort(t, s)
	token := port.check(t, r, stream("same"), idempotency.Started, nil)
	if err := s.Complete(t.Context(), r, token, answer()); err != nil {
		t.Fatal(err)
	}
	in := stream("same")
	now := epoch()
	in.Now = func() time.Time { return now }
	in.Body = onRead(func() { now = now.Add(idempotency.RecordTTL + time.Millisecond) }, in.Body)
	port.check(t, r, in, 0, idempotency.ErrLost)
}

func streamKeyRead(t *testing.T, d idempotencytest.SealedDB) {
	t.Helper()
	db := requireType[streamFixture](t, d)
	s := streamPort(t, db.Open(t, idempotencytest.TestWrapper(t, seedFirst)))
	in := stream("canary")
	in.Body = onRead(func() {
		db.ChangeRows(t, "ALTER TABLE idempotency_server_key RENAME TO unavailable_key")
	}, in.Body)
	got, err := s.BeginStream(t.Context(), ref("failure"), in)
	if err == nil || !reflect.ValueOf(got).IsZero() || len(db.RawFingerprint(t)) != 0 {
		t.Fatal("failed key lookup exposed a result or attached a fingerprint")
	}
	next := stream("unread")
	result, readErr := s.BeginStream(t.Context(), ref("another"), next)
	if readErr == nil || !reflect.ValueOf(result).IsZero() ||
		requireType[*bytes.Buffer](t, next.Body).Len() != len("unread") ||
		db.RecordCount(t) != 1 {
		t.Fatal("failed key lookup read a body or reserved a key")
	}
}
