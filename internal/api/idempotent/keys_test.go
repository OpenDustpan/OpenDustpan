package idempotent_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
)

const createdID = "obj-7"

// replayOutcome is what the second request with a key gets.
type replayOutcome struct {
	code     string
	objectID string
	status   int
}

// replayTwice sends one request twice with one key, to a route that answers
// the full answer, and returns what the second request gets and how many
// times the handler ran. It fails when the first answer is not the full
// answer or when the replay holds the secret.
func replayTwice(t *testing.T, secretID func(any) string) (replayOutcome, int) {
	t.Helper()

	full := idempotency.Answer{
		Status: http.StatusCreated, Headers: map[string]string{"Content-Type": "application/json"},
		Body: []byte(`{"id":"obj-7","token":"s3cret-value"}`),
	}
	store := idempotencytest.NewMemory()
	mw := newMiddleware(t, store, 1<<20)
	runs := 0
	c := idempotent.Call{
		Principal: caller, Build: builds(full), SecretAnswer: secretID, Required: false,
		Serve: func(w http.ResponseWriter, r *http.Request) {
			runs++

			finish(t, store, r)
			idempotent.Write(w, full)
		},
	}

	first, err := callWith(t, mw, c, nil)
	if err != nil || first.Code != http.StatusCreated || !strings.Contains(first.Body.String(), "s3cret-value") {
		t.Fatalf("first: %d %q, %v, want the full answer", first.Code, first.Body.String(), err)
	}

	again, err := callWith(t, mw, c, nil)
	if refusal, ok := errors.AsType[*idempotent.Error](err); ok {
		if strings.Contains(refusal.Message, "s3cret-value") || (again != nil && again.Body.Len() != 0) {
			t.Error("the replay holds the secret")
		}

		return replayOutcome{code: refusal.Answer.Code(), objectID: objectIDOf(refusal), status: refusal.Status}, runs
	}

	if err != nil {
		t.Fatalf("replay: %v", err)
	}

	return replayOutcome{code: "", objectID: "", status: again.Code}, runs
}

func TestSecretAnswerKeepsTheObjectID(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		secretID func(any) string
		want     replayOutcome
	}{
		"a secret answer": {
			secretID: func(any) string { return createdID },
			want:     replayOutcome{code: idempotent.CodeReplayedSecret, objectID: createdID, status: http.StatusConflict},
		},
		"a plain answer": {
			secretID: nil,
			want:     replayOutcome{code: "", objectID: "", status: http.StatusCreated},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, runs := replayTwice(t, tc.secretID)
			if got != tc.want {
				t.Errorf("replay = %+v, want %+v", got, tc.want)
			}

			if runs != 1 {
				t.Errorf("the handler ran %d times, want 1", runs)
			}
		})
	}
}

// recordStore is a Memory that shows the answers that it stores.
type recordStore struct {
	*idempotencytest.Memory

	stored []idempotency.Answer
}

// Complete implements idempotency.Store.
func (s *recordStore) Complete(ctx context.Context, ref idempotency.Ref, token string, a idempotency.Answer) error {
	s.stored = append(s.stored, a)

	if err := s.Memory.Complete(ctx, ref, token, a); err != nil {
		return fmt.Errorf("complete: %w", err)
	}

	return nil
}

// TestSecretAnswerIsNotStored proves that the record of a route whose answer
// holds a secret has no body and only the header with the ID of the object. The
// answer holds the secret in its body and in a header that a record can keep.
// The replay alone does not show this: it answers the ID whatever the record
// holds.
func TestSecretAnswerIsNotStored(t *testing.T) {
	t.Parallel()

	full := idempotency.Answer{
		Status: http.StatusCreated, Headers: map[string]string{"Location": "/things/s3cret-value"},
		Body: []byte(`{"id":"obj-7","token":"s3cret-value"}`),
	}
	store := &recordStore{Memory: idempotencytest.NewMemory(), stored: nil}
	c := plainCall(builds(full), func(w http.ResponseWriter, r *http.Request) {
		finish(t, store, r)
		idempotent.Write(w, full)
	})
	c.SecretAnswer = func(any) string { return createdID }

	rec, err := callWith(t, newMiddleware(t, store, 1<<20), c, nil)
	if err != nil || !strings.Contains(rec.Body.String(), "s3cret-value") {
		t.Fatalf("first: %d, %v, want the full answer", rec.Code, err)
	}

	if len(store.stored) != 1 {
		t.Fatalf("stored answers = %d, want 1", len(store.stored))
	}

	got := store.stored[0]
	if len(got.Body) != 0 {
		t.Errorf("the record holds a body of %d bytes, want none", len(got.Body))
	}

	if want := map[string]string{"X-Dustpan-Replay-Object": createdID}; !maps.Equal(got.Headers, want) {
		t.Errorf("the record holds %d headers, want only the ID of the object", len(got.Headers))
	}
}

// refusalOf returns the code and the status of the refusal in err, or empty
// values when err is nil.
func refusalOf(t *testing.T, err error) (string, int) {
	t.Helper()

	if err == nil {
		return "", 0
	}

	refusal, ok := errors.AsType[*idempotent.Error](err)
	if !ok {
		t.Fatalf("err = %v, want a refusal", err)
	}

	return refusal.Answer.Code(), refusal.Status
}

func TestRequiredKey(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		header     string
		wantCode   string
		wantStatus int
		wantRuns   int
		required   bool
	}{
		"required and missing": {
			header: "", required: true, wantCode: idempotent.CodeRequired, wantStatus: http.StatusBadRequest, wantRuns: 0,
		},
		"required and sent":     {header: "k1", required: true, wantCode: "", wantStatus: 0, wantRuns: 1},
		"optional and missing":  {header: "", required: false, wantCode: "", wantStatus: 0, wantRuns: 1},
		"optional and key sent": {header: "k2", required: false, wantCode: "", wantStatus: 0, wantRuns: 1},
		"required and not valid": {
			header: "bad\x01", required: true, wantCode: idempotent.CodeInvalidKey, wantStatus: http.StatusBadRequest, wantRuns: 0,
		},
		"optional and not valid": {
			header: "bad\x01", required: false, wantCode: idempotent.CodeInvalidKey, wantStatus: http.StatusBadRequest, wantRuns: 0,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			mw := newMiddleware(t, idempotencytest.NewMemory(), 1<<20)
			runs := 0
			c := idempotent.Call{
				Principal: caller, Build: noAnswer, SecretAnswer: nil, Required: tc.required,
				Serve: func(w http.ResponseWriter, _ *http.Request) {
					runs++

					w.WriteHeader(http.StatusConflict)
				},
			}

			_, err := callWith(t, mw, c, func(r *http.Request) {
				r.Header.Del(idempotent.Header)

				if tc.header != "" {
					r.Header.Set(idempotent.Header, tc.header)
				}
			})

			code, status := refusalOf(t, err)
			if code != tc.wantCode || status != tc.wantStatus {
				t.Errorf("refusal = %d %q, want %d %q", status, code, tc.wantStatus, tc.wantCode)
			}

			if runs != tc.wantRuns {
				t.Errorf("the handler ran %d times, want %d", runs, tc.wantRuns)
			}
		})
	}
}

func TestIfMatchIsPartOfTheRequest(t *testing.T) {
	t.Parallel()

	store := idempotencytest.NewMemory()
	mw := newMiddleware(t, store, 1<<20)
	answer := idempotency.Answer{Status: http.StatusOK, Headers: nil, Body: nil}
	c := idempotent.Call{
		Principal: caller, Build: builds(answer), SecretAnswer: nil, Required: false,
		Serve: func(w http.ResponseWriter, r *http.Request) {
			finish(t, store, r)
			idempotent.Write(w, answer)
		},
	}
	ifMatch := func(v string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set("If-Match", v) }
	}

	if _, err := callWith(t, mw, c, ifMatch(`"1"`)); err != nil {
		t.Fatalf("first: %v", err)
	}

	again, err := callWith(t, mw, c, ifMatch(`"1"`))
	if err != nil || again.Header().Get(idempotent.ReplayedHeader) != "true" {
		t.Errorf("same If-Match: %v %v, want a replay", err, again.Header())
	}

	_, err = callWith(t, mw, c, ifMatch(`"2"`))
	if refusal, ok := errors.AsType[*idempotent.Error](err); !ok || refusal.Answer.Code() != idempotent.CodeReused ||
		refusal.Status != http.StatusUnprocessableEntity {
		t.Errorf("another If-Match: err = %v, want 422 %s", err, idempotent.CodeReused)
	}

	_, err = callWith(t, mw, c, nil)
	if refusal, ok := errors.AsType[*idempotent.Error](err); !ok || refusal.Answer.Code() != idempotent.CodeReused {
		t.Errorf("no If-Match: err = %v, want %s", err, idempotent.CodeReused)
	}
}

// TestAKeyAnswersForItsObjectOnly proves that a key that a request on one object used
// never answers for another object behind the same path, that the key still answers when
// no object has the name, and that no answer sends the ID of the object.
func TestAKeyAnswersForItsObjectOnly(t *testing.T) {
	t.Parallel()

	store := idempotencytest.NewMemory()
	mw := newMiddleware(t, store, 1<<20)
	answer := idempotency.Answer{Status: http.StatusOK, Headers: nil, Body: nil}
	c := idempotent.Call{
		Principal: caller, Build: builds(answer), SecretAnswer: nil, Required: false,
		Serve: func(w http.ResponseWriter, r *http.Request) {
			finish(t, store, r)
			idempotent.Write(w, answer)
		},
	}
	send := func(objectID string) (*httptest.ResponseRecorder, error) {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/collections/payments", nil)
		r.Header.Set(idempotent.Header, "key-1")

		rec := httptest.NewRecorder()

		return rec, mw.HandleObject(rec, r, objectID, c)
	}

	if _, err := send("col-1"); err != nil {
		t.Fatalf("first: %v", err)
	}

	again, err := send("col-1")
	if err != nil || again.Header().Get(idempotent.ReplayedHeader) != "true" {
		t.Errorf("same object: %v %v, want a replay", err, again.Header())
	}

	gone, err := send("")
	if err != nil || gone.Header().Get(idempotent.ReplayedHeader) != "true" {
		t.Errorf("no object: %v %v, want a replay", err, gone.Header())
	}

	for name := range gone.Header() {
		if strings.Contains(strings.ToLower(name), "target") {
			t.Errorf("the replay sends the reserved header %s", name)
		}
	}

	_, err = send("col-2")
	wantReused(t, err)
}

// TestARecordWithNoObjectNeverAnswersForOne proves that a record that names no object
// does not replay for a request on an object.
func TestARecordWithNoObjectNeverAnswersForOne(t *testing.T) {
	t.Parallel()

	store := idempotencytest.NewMemory()
	mw := newMiddleware(t, store, 1<<20)
	refusal := idempotency.Answer{Status: http.StatusGone, Headers: nil, Body: nil}
	c := idempotent.Call{
		Principal: caller, Build: builds(refusal), SecretAnswer: nil, Required: false,
		// The request writes nothing, so the middleware stores the answer itself.
		Serve: func(w http.ResponseWriter, _ *http.Request) { idempotent.Write(w, refusal) },
	}
	send := func(key, objectID string) error {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/collections/payments", nil)
		r.Header.Set(idempotent.Header, key)

		return mw.HandleObject(httptest.NewRecorder(), r, objectID, c)
	}

	for key, ids := range map[string][2]string{"none": {"", "col-1"}, "other": {"col-1", "col-2"}} {
		if err := send(key, ids[0]); err != nil {
			t.Fatalf("first: %v", err)
		}

		if err := send(key, ids[0]); err != nil {
			t.Errorf("%s: same object = %v, want a replay", key, err)
		}

		wantReused(t, send(key, ids[1]))
	}
}

// wantReused fails the test when err is not the refusal of a used key.
func wantReused(t *testing.T, err error) {
	t.Helper()

	if refusal, ok := errors.AsType[*idempotent.Error](err); !ok || refusal.Answer.Code() != idempotent.CodeReused {
		t.Errorf("err = %v, want %s", err, idempotent.CodeReused)
	}
}

// TestIfNoneMatchIsPartOfTheRequest proves that a request that only makes an
// object is another request than one that can replace it, and than one that has
// the same value in If-Match.
func TestIfNoneMatchIsPartOfTheRequest(t *testing.T) {
	t.Parallel()

	store := idempotencytest.NewMemory()
	mw := newMiddleware(t, store, 1<<20)
	answer := idempotency.Answer{Status: http.StatusOK, Headers: nil, Body: nil}
	c := idempotent.Call{
		Principal: caller, Build: builds(answer), SecretAnswer: nil, Required: false,
		Serve: func(w http.ResponseWriter, r *http.Request) {
			finish(t, store, r)
			idempotent.Write(w, answer)
		},
	}
	header := func(name string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set(name, "*") }
	}

	if _, err := callWith(t, mw, c, header("If-None-Match")); err != nil {
		t.Fatalf("first: %v", err)
	}

	again, err := callWith(t, mw, c, header("If-None-Match"))
	if err != nil || again.Header().Get(idempotent.ReplayedHeader) != "true" {
		t.Errorf("same If-None-Match: %v %v, want a replay", err, again.Header())
	}

	for name, edit := range map[string]func(*http.Request){"no header": nil, "If-Match": header("If-Match")} {
		_, err = callWith(t, mw, c, edit)
		if refusal, ok := errors.AsType[*idempotent.Error](err); !ok || refusal.Answer.Code() != idempotent.CodeReused {
			t.Errorf("%s: err = %v, want %s", name, err, idempotent.CodeReused)
		}
	}
}

func TestTheFingerprintFramesQueryAndBody(t *testing.T) {
	t.Parallel()

	store := idempotencytest.NewMemory()
	mw := newMiddleware(t, store, 1<<20)
	answer := idempotency.Answer{Status: http.StatusOK, Headers: nil, Body: nil}
	c := idempotent.Call{
		Principal: caller, Build: builds(answer), SecretAnswer: nil, Required: false,
		Serve: func(w http.ResponseWriter, r *http.Request) {
			finish(t, store, r)
			idempotent.Write(w, answer)
		},
	}
	refused := func(err error) bool {
		refusal, ok := errors.AsType[*idempotent.Error](err)

		return ok && refusal.Answer.Code() == idempotent.CodeReused
	}

	// The old join put a zero byte between body and query: body "a\x00q" with
	// no query and body "a" with query "q" gave the same bytes.
	_, err := callWith(t, mw, c, func(r *http.Request) {
		r.Body = io.NopCloser(strings.NewReader("a\x00q"))
		r.URL.RawQuery = ""
	})
	if err != nil {
		t.Fatalf("first: %v", err)
	}

	_, err = callWith(t, mw, c, func(r *http.Request) {
		r.Body = io.NopCloser(strings.NewReader("a"))
		r.URL.RawQuery = "q"
	})
	if !refused(err) {
		t.Errorf("body a with query q: err = %v, want %s", err, idempotent.CodeReused)
	}
}

func TestEveryIfMatchValueIsPartOfTheRequest(t *testing.T) {
	t.Parallel()

	store := idempotencytest.NewMemory()
	mw := newMiddleware(t, store, 1<<20)
	answer := idempotency.Answer{Status: http.StatusOK, Headers: nil, Body: nil}
	c := idempotent.Call{
		Principal: caller, Build: builds(answer), SecretAnswer: nil, Required: false,
		Serve: func(w http.ResponseWriter, r *http.Request) {
			finish(t, store, r)
			idempotent.Write(w, answer)
		},
	}
	values := func(v ...string) func(*http.Request) {
		return func(r *http.Request) { r.Header["If-Match"] = v }
	}

	if _, err := callWith(t, mw, c, values(`"1"`, `"2"`)); err != nil {
		t.Fatalf("first: %v", err)
	}

	again, err := callWith(t, mw, c, values(`"1"`, `"2"`))
	if err != nil || again.Header().Get(idempotent.ReplayedHeader) != "true" {
		t.Errorf("same values: %v %v, want a replay", err, again.Header())
	}

	_, err = callWith(t, mw, c, values(`"1"`, `"3"`))
	if refusal, ok := errors.AsType[*idempotent.Error](err); !ok || refusal.Answer.Code() != idempotent.CodeReused {
		t.Errorf("another second value: err = %v, want %s", err, idempotent.CodeReused)
	}
}

// logged returns a Middleware whose log goes to the returned buffer.
func logged(t *testing.T, store idempotency.Store) (*idempotent.Middleware, *bytes.Buffer) {
	t.Helper()

	var out bytes.Buffer

	mw, err := idempotent.New(idempotent.Config{
		Store: store, Logger: slog.New(slog.NewTextHandler(&out, nil)), Now: nil, MaxBodyBytes: 1 << 20,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return mw, &out
}

func TestASuccessWithoutFinishIsNotStored(t *testing.T) {
	t.Parallel()

	mw, out := logged(t, idempotencytest.NewMemory())
	runs := 0
	serve := func(w http.ResponseWriter, _ *http.Request) {
		runs++

		w.WriteHeader(http.StatusCreated)
	}

	for range 2 {
		if _, err := call(t, mw, serve); err != nil {
			t.Fatalf("call: %v", err)
		}
	}

	if runs != 2 {
		t.Errorf("the handler ran %d times, want 2: a 2xx answer outside the transaction is not stored", runs)
	}

	if !strings.Contains(out.String(), "level=ERROR") {
		t.Errorf("log = %q, want an error", out.String())
	}
}

// TestASuccessWithNothingToWriteIsStored proves that a request that writes
// nothing gets its answer again and does not run a second time.
func TestASuccessWithNothingToWriteIsStored(t *testing.T) {
	t.Parallel()

	mw, out := logged(t, idempotencytest.NewMemory())
	runs := 0
	serve := func(w http.ResponseWriter, r *http.Request) {
		runs++

		idempotency.NothingToWrite(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}

	for i := range 2 {
		got, err := call(t, mw, serve)
		if err != nil || got.Code != http.StatusNoContent {
			t.Fatalf("call: %d, %v, want 204", got.Code, err)
		}

		if again := got.Header().Get("Idempotent-Replayed") == "true"; again != (i == 1) {
			t.Errorf("call %d: replayed = %t", i+1, again)
		}
	}

	if runs != 1 || out.Len() != 0 {
		t.Errorf("runs = %d, log = %q, want 1 run and no log", runs, out.String())
	}
}

// TestASecretWithNothingToWriteIsNotStored proves that a route whose answer
// holds a secret keeps no answer when the request wrote nothing: that answer is
// the full one, with the secret.
func TestASecretWithNothingToWriteIsNotStored(t *testing.T) {
	t.Parallel()

	mw, out := logged(t, idempotencytest.NewMemory())
	runs := 0
	c := plainCall(noAnswer, func(w http.ResponseWriter, r *http.Request) {
		runs++

		idempotency.NothingToWrite(r.Context())
		w.WriteHeader(http.StatusOK)
	})
	c.SecretAnswer = func(any) string { return createdID }

	for i := range 2 {
		got, err := callWith(t, mw, c, nil)
		if err != nil || got.Header().Get("Idempotent-Replayed") != "" {
			t.Errorf("call %d = %v, %v, want no replay", i+1, got, err)
		}
	}

	if runs != 2 || !strings.Contains(out.String(), "level=ERROR") {
		t.Errorf("runs = %d, log = %q, want 2 runs and an error", runs, out.String())
	}
}

func TestAnAnswerOverTheLimitIsNotStored(t *testing.T) {
	t.Parallel()

	mw, out := logged(t, idempotencytest.NewMemory())
	runs := 0
	big := bytes.Repeat([]byte("x"), idempotency.MaxAnswerBytes+1)
	serve := func(w http.ResponseWriter, _ *http.Request) {
		runs++

		w.WriteHeader(http.StatusGone)

		if _, err := w.Write(big); err != nil {
			t.Errorf("write: %v", err)
		}
	}

	for range 2 {
		got, err := call(t, mw, serve)
		if err != nil || got.Code != http.StatusGone || got.Body.Len() != len(big) {
			t.Fatalf("call: %d, %d bytes, %v, want the whole answer", got.Code, got.Body.Len(), err)
		}
	}

	if runs != 2 {
		t.Errorf("the handler ran %d times, want 2: the big answer is not stored", runs)
	}

	if !strings.Contains(out.String(), "over the size limit") {
		t.Errorf("log = %q, want the size limit", out.String())
	}
}

// objectIDOf returns the objectID argument of the answer of refusal.
func objectIDOf(refusal *idempotent.Error) string {
	id, ok := refusal.Answer.Args()["objectID"].(string)
	if !ok {
		return ""
	}

	return id
}
