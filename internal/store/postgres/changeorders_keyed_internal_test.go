package postgres

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/identity"
)

// errKeyedResult reports a result of a keyed write that is not a change
// order.
var errKeyedResult = errors.New("the result is not a change order")

// keyedEntry returns the audit entry of a keyed write of the test.
func keyedEntry() []audit.Entry {
	return []audit.Entry{{
		At: time.UnixMilli(1_800_000_000_000).UTC(), Namespace: "acme", Subject: "alice", IDPSubject: "", TokenID: "",
		Action: "test:keyed", Object: "acme", Version: "", ValuePath: "", ValueCount: nil, Changes: nil,
		SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "",
		JobID: "", Reason: "", Origin: nil,
	}}
}

// keyedCompletion begins the key of ref and returns its completion, which
// answers the state of the change order that the write returns.
func keyedCompletion(t *testing.T, keys idempotency.Store, ref idempotency.Ref) *idempotency.Completion {
	t.Helper()

	started, err := keys.Begin(t.Context(), ref, []byte(ref.Key), time.UnixMilli(1_800_000_000_000))
	if err != nil || started.Outcome != idempotency.Started {
		t.Fatalf("begin = %+v, %v, want Started", started, err)
	}

	return idempotency.NewCompletion(ref, started.Token, func(result any) (idempotency.Answer, error) {
		o, ok := result.(changeorder.Order)
		if !ok {
			return idempotency.Answer{}, errKeyedResult
		}

		return idempotency.Answer{Status: http.StatusOK, Headers: nil, Body: []byte(o.State())}, nil
	})
}

// wantReplay fails the test unless a second request with ref replays body.
func wantReplay(t *testing.T, keys idempotency.Store, ref idempotency.Ref, body string) {
	t.Helper()

	replay, err := keys.Begin(t.Context(), ref, []byte(ref.Key), time.UnixMilli(1_800_000_000_000))
	if err != nil || replay.Outcome != idempotency.Replayed || string(replay.Answer.Body) != body {
		t.Fatalf("replay = %+v, %v, want Replayed with %q", replay, err, body)
	}
}

// TestChangeOrderKeyedWritesStoreTheAnswer proves that a create and a close
// with an Idempotency-Key store the answer in the transaction of the write,
// so a replay answers the first answer. Each assertion fails when the store
// does not call Finish.
func TestChangeOrderKeyedWritesStoreTheAnswer(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	keys := fx.Idempotency(idempotencytest.TestWrapper(t, 1))
	f := fx.MakeNamespace(t, "acme")
	alice := changeorder.Actor{PrincipalID: "prn-alice", Subject: "alice", Kind: identity.KindPerson, Agent: ""}

	o, err := changeorder.NewOrder(changeorder.Input{
		Namespace: "acme", Title: "Rotate keys", Description: "", Creator: alice,
		Units: []identity.Object{fx.AddUnit(t, "acme", "opentofu", "db")},
	}, time.UnixMilli(1_800_000_000_000))
	if err != nil {
		t.Fatalf("NewOrder: %v", err)
	}

	createRef := idempotency.Ref{Principal: "prn-alice", Method: http.MethodPost, Path: "/co", Key: "key-create"}
	created := keyedCompletion(t, keys, createRef)

	_, err = fx.CreateChangeOrder(idempotency.WithCompletion(t.Context(), created), o,
		changeorder.Fenced{Fence: f, Entries: keyedEntry()})
	if err != nil || !created.Stored() {
		t.Fatalf("CreateChangeOrder = %v, stored %v, want the answer stored", err, created.Stored())
	}

	wantReplay(t, keys, createRef, "planning")

	closeRef := idempotency.Ref{Principal: "prn-alice", Method: http.MethodPost, Path: "/co/close", Key: "key-close"}
	closed := keyedCompletion(t, keys, closeRef)

	_, err = fx.CloseChangeOrder(idempotency.WithCompletion(t.Context(), closed), o.ID(),
		changeorder.Closure{By: alice, Reason: "Done.", At: time.UnixMilli(1_800_000_001_000)}, 1,
		changeorder.Fenced{Fence: f, Entries: keyedEntry()})
	if err != nil || !closed.Stored() {
		t.Fatalf("CloseChangeOrder = %v, stored %v, want the answer stored", err, closed.Stored())
	}

	wantReplay(t, keys, closeRef, "closed")
}
