package storetest

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/installation"
)

// noContentStatus is the status of the stored answers of the deletes.
const noContentStatus = 204

// testAgreementKeyedDelete proves for each delete that the answer of a keyed
// request is stored with the delete, that a delete of no row stores no answer,
// and that a lost record of the request rolls the delete back.
func testAgreementKeyedDelete(t *testing.T, s AgreementStore, records idempotency.Store) {
	t.Helper()

	recordAgreementKey(t, s, agreementKeyUse(1), 0)
	recordAgreementTokens(t, s, 0, "a")

	deletes := map[string]struct {
		run     func(ctx context.Context, id string, e audit.Entry) error
		id      string
		missing error
	}{
		"signing-key": {s.DeleteSigningKey, requireAgreementKeys(t, s, 1)[0].ID, installation.ErrSigningKeyNotFound},
		"token": {
			s.DeleteBootstrapToken, requireAgreementPositions(t, s, 1)[0].ID, installation.ErrTokenRecordNotFound,
		},
	}

	for name, del := range deletes {
		ref := func(key string) idempotency.Ref {
			return idempotency.Ref{Principal: "alice", Method: "DELETE", Path: "/" + name, Key: idempotency.Key(key)}
		}

		// No request began with this key, so the store has no pending record.
		lost := agreementCompletion(ref("lost"), "no-token")
		if err := del.run(idempotency.WithCompletion(t.Context(), lost), del.id, agreementEntry(1)); !errors.Is(
			err, idempotency.ErrLost,
		) || lost.Stored() {
			t.Fatalf("%s: delete with a lost record = %v, stored %t; want ErrLost, false", name, err, lost.Stored())
		}

		kept := agreementCompletion(ref("kept"), beginAgreement(t, records, ref("kept")))
		if err := del.run(idempotency.WithCompletion(t.Context(), kept), del.id, agreementEntry(1)); err != nil {
			t.Fatalf("%s: delete after the lost record = %v, want the row in place", name, err)
		}

		res, err := records.Begin(t.Context(), ref("kept"), []byte("body"), agreementAt(0))
		if err != nil || res.Outcome != idempotency.Replayed || res.Answer.Status != noContentStatus {
			t.Fatalf("%s: repeat = outcome %d, status %d, %v; want a replay of 204",
				name, res.Outcome, res.Answer.Status, err)
		}

		none := agreementCompletion(ref("none"), beginAgreement(t, records, ref("none")))
		if err := del.run(idempotency.WithCompletion(t.Context(), none), del.id, agreementEntry(2)); !errors.Is(
			err, del.missing,
		) || none.Stored() {
			t.Fatalf("%s: delete of no row = %v, stored %t; want %v, false", name, err, none.Stored(), del.missing)
		}
	}
}

// beginAgreement starts the request of ref and returns the token of its record.
func beginAgreement(t *testing.T, records idempotency.Store, ref idempotency.Ref) string {
	t.Helper()

	res, err := records.Begin(t.Context(), ref, []byte("body"), agreementAt(0))
	if err != nil || res.Outcome != idempotency.Started {
		t.Fatalf("begin %s = outcome %d, %v, want Started", ref.Key, res.Outcome, err)
	}

	return res.Token
}

func agreementCompletion(ref idempotency.Ref, token string) *idempotency.Completion {
	return idempotency.NewCompletion(ref, token, func(any) (idempotency.Answer, error) {
		return idempotency.Answer{Status: noContentStatus, Headers: nil, Body: nil}, nil
	})
}
