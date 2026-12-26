package gatetest

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/idempotency"
)

// completionStatus is the status of the answers that the cases build.
const completionStatus = 200

var errNotWritten = errors.New("the store did not pass the expected result")

// completionTime is the time of the replay records.
func completionTime() time.Time { return time.UnixMilli(1_760_000_000_000) }

// writtenText names the object and the version of a put of the kind T.
func writtenText[T gate.Object](result any) (string, bool) {
	obj, ok := result.(T)
	if !ok {
		return "", false
	}

	return fmt.Sprintf("%s@%d", obj.Ref().ID, obj.Ref().Version), true
}

// deletedText names the object and the version of a delete.
func deletedText(result any) (string, bool) {
	ref, ok := result.(gate.ObjectRef)

	return fmt.Sprintf("deleted %s@%d", ref.ID, ref.Version), ok
}

// keyedWrite is one request with a replay record.
type keyedWrite struct {
	c   *idempotency.Completion
	ref idempotency.Ref
}

// begin starts a replay record. The answer of the request holds the text of
// the result of the write.
func begin(t *testing.T, h Harness, key string, text func(result any) (string, bool)) keyedWrite {
	t.Helper()

	ref := idempotency.Ref{Principal: "alice", Method: "PUT", Path: "/gates/a", Key: idempotency.Key(key)}

	c := idempotency.NewCompletion(
		ref,
		start(t, h, ref, completionTime()),
		func(result any) (idempotency.Answer, error) {
			body, ok := text(result)
			if !ok {
				return idempotency.Answer{}, errNotWritten
			}

			return idempotency.Answer{Status: completionStatus, Headers: nil, Body: []byte(body)}, nil
		},
	)

	return keyedWrite{c: c, ref: ref}
}

// ctx returns a context that carries the Completion of the request.
func (k keyedWrite) ctx(t *testing.T) context.Context {
	t.Helper()

	return idempotency.WithCompletion(t.Context(), k.c)
}

// start begins a request at the time at, and returns the token of its record.
func start(t *testing.T, h Harness, ref idempotency.Ref, at time.Time) string {
	t.Helper()

	res, err := h.Records.Begin(t.Context(), ref, []byte("body"), at)
	if err != nil || res.Outcome != idempotency.Started {
		t.Fatalf("Begin() = outcome %d, %v, want Started", res.Outcome, err)
	}

	return res.Token
}

// wantReplay checks that a repeat of the request finds the answer want.
func (k keyedWrite) wantReplay(t *testing.T, h Harness, want string) {
	t.Helper()

	res, err := h.Records.Begin(t.Context(), k.ref, []byte("body"), completionTime())
	if err != nil || res.Outcome != idempotency.Replayed || string(res.Answer.Body) != want || !k.c.Stored() {
		t.Fatalf("repeat = outcome %d, body %q, %v, stored %t; want Replayed, %q, nil, true",
			res.Outcome, res.Answer.Body, err, k.c.Stored(), want)
	}
}

// atInstallation runs a case with the installation in place of acme.
func atInstallation[T gate.Object](run func(*testing.T, objFixture[T])) func(*testing.T, objFixture[T]) {
	return func(t *testing.T, f objFixture[T]) {
		t.Helper()

		f.acme, f.acmeScope = zeroFence(), gate.InstallationScope()
		run(t, f)
	}
}

// entry returns an audit entry for a write at the scope of acme.
func (f objFixture[T]) entry() audit.Entry {
	if f.acmeScope == gate.InstallationScope() {
		return serverEntry()
	}

	return entry("acme")
}

// mustPutOwn stores the object a at the scope of acme.
func (f objFixture[T]) mustPutOwn(t *testing.T) int64 {
	t.Helper()

	v, err := f.objs.Put(t.Context(), sample[T](t, f.acmeScope, "a", "one"), 0, f.acme, f.entry())
	if err != nil {
		t.Fatalf("Put(a) = %v", err)
	}

	return v
}

func testCompletionPut[T gate.Object](t *testing.T, f objFixture[T]) {
	t.Helper()

	created := begin(t, f.h, "create", writtenText[T])
	_, err := f.objs.Put(created.ctx(t), sample[T](t, f.acmeScope, "a", "one"), 0, f.acme, f.entry())
	if err != nil {
		t.Fatalf("Put(new) = %v", err)
	}

	created.wantReplay(t, f.h, "a@1")

	replaced := begin(t, f.h, "replace", writtenText[T])
	_, err = f.objs.Put(replaced.ctx(t), sample[T](t, f.acmeScope, "a", "two"), 1, f.acme, f.entry())
	if err != nil {
		t.Fatalf("Put(replace) = %v", err)
	}

	replaced.wantReplay(t, f.h, "a@2")
}

func testCompletionDelete[T gate.Object](t *testing.T, f objFixture[T]) {
	t.Helper()

	v := f.mustPutOwn(t)

	k := begin(t, f.h, "delete", deletedText)
	if err := f.objs.Delete(k.ctx(t), ref(f.acmeScope, v), f.acme, f.entry()); err != nil {
		t.Fatalf("Delete() = %v", err)
	}

	k.wantReplay(t, f.h, "deleted a@1")
}

func testCompletionRefused[T gate.Object](t *testing.T, f objFixture[T]) {
	t.Helper()

	f.put(t, sample[T](t, f.acmeScope, "a", "one"), 0)

	k := begin(t, f.h, "refused", writtenText[T])
	_, err := f.objs.Put(k.ctx(t), sample[T](t, f.acmeScope, "a", "two"), 0, f.acme, entry("acme"))
	wantErr(t, "Put(prev 0, exists)", err, gate.ErrConflict)

	res, err := f.h.Records.Begin(t.Context(), k.ref, []byte("body"), completionTime())
	if err != nil || res.Outcome != idempotency.InProgress || k.c.Stored() {
		t.Fatalf("repeat after a refused put = outcome %d, %v, stored %t; want InProgress, nil, false",
			res.Outcome, err, k.c.Stored())
	}
}

// testCompletionLost lets a retry take the key of a request before its write.
// The write then changes nothing: the store finishes the answer in the
// transaction of the write.
func testCompletionLost[T gate.Object](t *testing.T, f objFixture[T]) {
	t.Helper()

	late := completionTime().Add(idempotency.PendingTTL + time.Second)

	put := begin(t, f.h, "lost-put", writtenText[T])
	start(t, f.h, put.ref, late)

	_, err := f.objs.Put(put.ctx(t), sample[T](t, f.acmeScope, "a", "one"), 0, f.acme, entry("acme"))
	wantErr(t, "Put(lost record)", err, idempotency.ErrLost)

	_, err = f.objs.Get(t.Context(), f.acmeScope, "a")
	wantErr(t, "Get(lost put)", err, gate.ErrNotFound)

	v := f.put(t, sample[T](t, f.acmeScope, "a", "one"), 0)

	remove := begin(t, f.h, "lost-delete", deletedText)
	start(t, f.h, remove.ref, late)

	err = f.objs.Delete(remove.ctx(t), ref(f.acmeScope, v), f.acme, entry("acme"))
	wantErr(t, "Delete(lost record)", err, idempotency.ErrLost)
	f.mustGet(t, f.acmeScope, "a")
}
