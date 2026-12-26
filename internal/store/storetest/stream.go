package storetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/maintenance"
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
	streamReplayGuards(t, newDB)
	streamDamagedRows(t, newDB)
	for name, run := range map[string]func(*testing.T, idempotencytest.SealedDB){
		"simultaneous": streamSimultaneous, "expired replay": streamExpiredReplay,
		"key read": streamKeyRead, "rollback": streamRollback, "premature": streamPremature,
		"retry": streamRetry, "replacement": streamReplacement, "rotation": streamRotation, "limits": streamLimits,
		"release": streamRelease, "failed release": streamFailedRelease, "canceled read": streamCanceledRead,
		"database clock": streamDatabaseClock, "key change": streamKeyChange,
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
	if d.RecordCount(t) != 0 {
		t.Fatal("expired owner attached or kept its key")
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
	if requireType[*bytes.Buffer](t, in.Body).Len() != 1 || d.RecordCount(t) != 0 {
		t.Fatal("bad probe or kept key")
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
	if err == nil || !reflect.ValueOf(got).IsZero() || db.RecordCount(t) != 0 {
		t.Fatal("failed attachment exposed a result or kept the key")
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
			switch name {
			case "attached", "changed key", "server key":
				// The record still has the token of this attempt.
				if db.RecordCount(t) != 0 {
					t.Fatal("a failed request kept its key")
				}
			default:
				if db.RecordCount(t) != 1 || !bytes.Equal(saved, db.RawFingerprint(t)) {
					t.Fatal("changed a foreign record")
				}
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
	if err == nil || !reflect.ValueOf(got).IsZero() || db.RecordCount(t) != 0 {
		t.Fatal("failed key lookup exposed a result or kept the key")
	}
	next := stream("unread")
	result, readErr := s.BeginStream(t.Context(), ref("another"), next)
	if readErr == nil || !reflect.ValueOf(result).IsZero() ||
		requireType[*bytes.Buffer](t, next.Body).Len() != len("unread") ||
		db.RecordCount(t) != 0 {
		t.Fatal("failed key lookup read a body or reserved a key")
	}
}

// streamRelease proves that a failed read frees its own key and no other.
func streamRelease(t *testing.T, d idempotencytest.SealedDB) {
	t.Helper()
	s := d.Open(t, idempotencytest.TestWrapper(t, seedFirst))
	st := streamPort(t, s)
	r := ref("release")
	fail := func(before func()) codec.Stream {
		in := stream("")
		in.Body = readFunc(func([]byte) (int, error) { before(); return 0, errReaderCanary })
		return in
	}
	st.check(t, r, stream("0123456789"), 0, codec.ErrStreamLimit)
	st.check(t, r, fail(func() {}), 0, codec.ErrStreamRead)
	if d.RecordCount(t) != 0 {
		t.Fatal("a failed read kept its key")
	}

	now := epoch().Add(idempotency.PendingTTL + time.Millisecond)
	var token string
	st.check(t, r, fail(func() {
		next := stream("new")
		next.Now = func() time.Time { return now }
		token = st.check(t, r, next, idempotency.Started, nil)
	}), 0, codec.ErrStreamRead)
	if err := s.Complete(t.Context(), r, token, answer()); err != nil {
		t.Fatalf("a failed read freed the key of another request: %v", err)
	}

	st.check(t, r, stream("0123456789"), 0, codec.ErrStreamLimit)
	if d.RecordCount(t) != 1 {
		t.Fatal("a failed replay read removed the completed record")
	}
}

func streamCanceledRead(t *testing.T, d idempotencytest.SealedDB) {
	t.Helper()
	s := streamPort(t, d.Open(t, idempotencytest.TestWrapper(t, seedFirst)))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	in := stream("")
	in.Body = readFunc(func([]byte) (int, error) { cancel(); return 0, errReaderCanary })
	_, err := s.BeginStream(ctx, ref("canceled"), in)
	if !errors.Is(err, codec.ErrStreamRead) || !errors.Is(err, context.Canceled) || errors.Is(err, errReaderCanary) {
		t.Fatalf("error = %v, want the read error and the canceled context", err)
	}
	if d.RecordCount(t) != 0 {
		t.Fatal("a canceled read kept its key")
	}

	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	in.Body = readFunc(func([]byte) (int, error) { cancel(); return 0, io.EOF })
	if _, err = s.BeginStream(ctx, ref("canceled"), in); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the canceled context", err)
	}
	if d.RecordCount(t) != 0 {
		t.Fatal("a cancel after the read kept the key")
	}
}

// streamFailedRelease wants both errors: the caller answers the first one, and
// the second one says why a retry must wait.
func streamFailedRelease(t *testing.T, d idempotencytest.SealedDB) {
	t.Helper()
	db := requireType[streamFixture](t, d)
	s := streamPort(t, db.Open(t, idempotencytest.TestWrapper(t, seedFirst)))
	in := stream("")
	in.Body = onRead(func() {
		db.ChangeRows(t, "ALTER TABLE idempotency_records RENAME TO unavailable")
	}, bytes.NewBufferString("0123456789"))
	_, err := s.BeginStream(t.Context(), ref("failed release"), in)
	if !errors.Is(err, codec.ErrStreamLimit) || !strings.Contains(err.Error(), "free the key of a failed request") {
		t.Fatalf("error = %v, want the limit and the failed release", err)
	}
}

// streamDatabaseClock leaves Now empty, as production does.
func streamDatabaseClock(t *testing.T, d idempotencytest.SealedDB) {
	t.Helper()
	db := requireType[streamFixture](t, d)
	s := db.Open(t, idempotencytest.TestWrapper(t, seedFirst))
	st := streamPort(t, s)
	age := func(d time.Duration) func() {
		return func() {
			const query = "UPDATE idempotency_records SET created_at_ms = created_at_ms - %d"
			db.ChangeRows(t, fmt.Sprintf(query, d.Milliseconds()))
		}
	}
	live := func(before func()) codec.Stream {
		return codec.Stream{Body: onRead(before, bytes.NewBufferString("same")), Limit: streamLimit, Now: nil}
	}
	const half = 2
	r := ref("clock")
	st.check(t, r, live(age(idempotency.PendingTTL+time.Millisecond)), 0, idempotency.ErrLost)

	r = ref("clock-replay")
	token := st.check(t, r, live(age(idempotency.PendingTTL/half)), idempotency.Started, nil)
	if err := s.Complete(t.Context(), r, token, answer()); err != nil {
		t.Fatal(err)
	}
	st.check(t, r, live(age(idempotency.RecordTTL/half)), idempotency.Replayed, nil)
	st.check(t, r, live(age(idempotency.RecordTTL/half+time.Millisecond)), 0, idempotency.ErrLost)
}

// streamKeyChange starts a stream first after a change of the key-encryption
// key, so the stream itself resets the server key.
func streamKeyChange(t *testing.T, d idempotencytest.SealedDB) {
	t.Helper()
	old := streamPort(t, d.Open(t, idempotencytest.TestWrapper(t, seedFirst)))
	old.check(t, ref("before"), stream("body"), idempotency.Started, nil)
	next := streamPort(t, d.Open(t, idempotencytest.TestWrapper(t, seedSecond)))
	next.check(t, ref("before"), stream("body"), idempotency.Started, nil)
	if d.RecordCount(t) != 1 {
		t.Fatal("the reset kept a record of the old key")
	}
}

// completeStream writes one completed record of ref("done") to db.
func completeStream(t *testing.T, db streamFixture) streamChecks {
	t.Helper()
	s := db.Open(t, idempotencytest.TestWrapper(t, seedFirst))
	st := streamPort(t, s)
	token := st.check(t, ref("done"), stream("same"), idempotency.Started, nil)
	if err := s.Complete(t.Context(), ref("done"), token, answer()); err != nil {
		t.Fatal(err)
	}
	return st
}

// streamReplayGuards changes one field of the completed record during the
// read of a replay.
func streamReplayGuards(t *testing.T, newDB idempotencytest.SealedFactory) {
	t.Helper()
	for name, change := range map[string]string{
		"owner": "token='another'", "principal": "principal='another'", "path": "path='/elsewhere'",
		"method": "method='PUT'", "key": "idem_key='another'", "pending": "status=0",
	} {
		t.Run("replay "+name, func(t *testing.T) {
			t.Parallel()
			db := requireType[streamFixture](t, newDB(t))
			st := completeStream(t, db)
			in := stream("same")
			in.Body = onRead(func() { db.ChangeRows(t, "UPDATE idempotency_records SET "+change) }, in.Body)
			st.check(t, ref("done"), in, 0, idempotency.ErrLost)
		})
	}
}

// streamDamagedRows gives a completed record that must not be replayed.
func streamDamagedRows(t *testing.T, newDB idempotencytest.SealedFactory) {
	t.Helper()
	for name, change := range map[string]string{
		"token": "token=''", "status": "status=404",
		"fingerprint": "fingerprint=(SELECT wrapped_key FROM idempotency_server_key)",
	} {
		t.Run("damaged "+name, func(t *testing.T) {
			t.Parallel()
			db := requireType[streamFixture](t, newDB(t))
			st := completeStream(t, db)
			db.ChangeRows(t, "UPDATE idempotency_records SET "+change)
			in := stream("same")
			st.check(t, ref("done"), in, 0, idempotency.ErrInvalid)
			if requireType[*bytes.Buffer](t, in.Body).Len() != len("same") {
				t.Fatal("read the body for a damaged record")
			}
		})
	}
}

// CheckStreamInMaintenance checks that s, in maintenance mode, refuses a stream
// before it reads the body.
func CheckStreamInMaintenance(t *testing.T, s idempotency.Store) {
	t.Helper()
	in := stream("body")
	streamPort(t, s).check(t, ref("maintenance"), in, 0, maintenance.ErrInMaintenance)
	if requireType[*bytes.Buffer](t, in.Body).Len() != len("body") {
		t.Fatal("read the body in maintenance mode")
	}
}
