package forge_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/forge"
)

const eventOpKind = "git-host-event.review"

var errPlan = errors.New("the planner cannot plan")

// planned returns a rig whose service has planner for a review event, and the
// hook ID.
func planned(t *testing.T, planner forge.EventPlanner) (*rig, string) {
	t.Helper()

	r := newRigWith(t, map[forge.EventKind]forge.EventPlanner{forge.EventReview: planner})
	view := r.register(t)
	r.assign(t, "101", "acme")

	return r, view.HookID
}

func TestReceiveEventStartsTheOperationOfItsPlanner(t *testing.T) {
	t.Parallel()
	r, hook := planned(t, forge.HintPlanner(forge.KindGitHub, eventOpKind, 2))
	req := request(secretCanary)

	got, err := r.svc.ReceiveEvent(t.Context(), hook, req)
	if err != nil {
		t.Fatalf("receive: %v", err)
	}

	if len(r.store.receipts) != 1 || r.store.receipts[0].Start == nil || got.Start == nil {
		t.Fatalf("receipts = %+v, want one receipt with an operation", r.store.receipts)
	}

	sum := sha256.Sum256(req.Body)
	start := r.store.receipts[0].Start

	// The key holds the digest of the signed body, not the delivery ID, which
	// no signature covers.
	if want := "git-host-event/github/" + hex.EncodeToString(sum[:]); start.Key != want {
		t.Fatalf("start key = %q, want %q", start.Key, want)
	}

	if start.Kind != eventOpKind || start.Version != 2 {
		t.Fatalf("start = %+v, want the kind and the version of the planner", start)
	}

	hint, err := forge.ParseEventHint(start.Input)
	if err != nil {
		t.Fatalf("parse the hint: %v", err)
	}

	want := forge.EventHint{
		Forge: forge.KindGitHub, InstallationID: "101", Repo: "acme/app", ReviewID: "7", DeliveryID: "delivery-1",
	}
	if hint != want {
		t.Fatalf("hint = %+v, want %+v", hint, want)
	}
}

func TestReceiveEventOfAKindWithNoPlannerStartsNothing(t *testing.T) {
	t.Parallel()
	r, hook := planned(t, forge.HintPlanner(forge.KindGitHub, eventOpKind, 0))

	if _, err := r.svc.ReceiveEvent(t.Context(), hook, request(secretCanary, "Kind", "ping")); err != nil {
		t.Fatalf("receive: %v", err)
	}

	if len(r.store.receipts) != 1 || r.store.receipts[0].Start != nil {
		t.Fatalf("receipts = %+v, want one receipt with no operation", r.store.receipts)
	}
}

func TestReceiveEventThatThePlannerSkipsStartsNothing(t *testing.T) {
	t.Parallel()
	r, hook := planned(t, func(forge.Event) (forge.EventOperation, bool, error) {
		return forge.EventOperation{Kind: "", Version: 0, Input: nil}, false, nil
	})

	if _, err := r.svc.ReceiveEvent(t.Context(), hook, request(secretCanary)); err != nil {
		t.Fatalf("receive: %v", err)
	}

	if len(r.store.receipts) != 1 || r.store.receipts[0].Start != nil {
		t.Fatalf("receipts = %+v, want one receipt with no operation", r.store.receipts)
	}
}

// TestReceiveEventThatCannotBePlannedIsRefused proves that the service stores
// no receipt for an event whose operation it cannot start: a stored receipt
// would make the next delivery a duplicate, and the effect would be lost.
func TestReceiveEventThatCannotBePlannedIsRefused(t *testing.T) {
	t.Parallel()

	for name, planner := range map[string]forge.EventPlanner{
		"the planner fails": func(forge.Event) (forge.EventOperation, bool, error) {
			return forge.EventOperation{Kind: "", Version: 0, Input: nil}, false, errPlan
		},
		"the operation has no kind": func(forge.Event) (forge.EventOperation, bool, error) {
			return forge.EventOperation{Kind: "", Version: 0, Input: nil}, true, nil
		},
		"the operation has a bad version": func(forge.Event) (forge.EventOperation, bool, error) {
			return forge.EventOperation{Kind: eventOpKind, Version: -1, Input: nil}, true, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, hook := planned(t, planner)

			_, err := r.svc.ReceiveEvent(t.Context(), hook, request(secretCanary))
			wantRefusal(t, err, forge.EventReasonOther)

			if r.store.receiptCalls != 0 {
				t.Fatal("the service sent a receipt with no operation to the store")
			}
		})
	}
}

// TestAnEventThatFailsACheckIsNotPlanned proves that a planner sees only an
// event that passed each check of the intake.
func TestAnEventThatFailsACheckIsNotPlanned(t *testing.T) {
	t.Parallel()
	r, hook := planned(t, func(forge.Event) (forge.EventOperation, bool, error) {
		t.Error("the planner got an event that a check refuses")

		return forge.EventOperation{Kind: "", Version: 0, Input: nil}, false, nil
	})

	_, err := r.svc.ReceiveEvent(t.Context(), hook, request("a secret that the registration does not hold"))
	wantRefusal(t, err, forge.EventReasonSignature)

	_, err = r.svc.ReceiveEvent(t.Context(), hook, request(secretCanary, "Install", "999"))
	wantRefusal(t, err, forge.EventReasonNotAssigned)
}

func TestParseEventHintRefusesHostileInput(t *testing.T) {
	t.Parallel()

	const good = `{"forge":"github","installationID":"101","repo":"acme/app","reviewID":"7","deliveryID":"d"}`

	if _, err := forge.ParseEventHint([]byte(good)); err != nil {
		t.Fatalf("parse a good hint: %v", err)
	}

	for name, input := range map[string]string{
		"empty":                  "",
		"null":                   "null",
		"a list":                 "[]",
		"an unknown field":       good[:len(good)-1] + `,"extra":1}`,
		"two values":             good + good,
		"no forge":               `{"installationID":"101","repo":"acme/app","reviewID":"7","deliveryID":"d"}`,
		"no installation":        `{"forge":"github","repo":"acme/app","reviewID":"7","deliveryID":"d"}`,
		"a hostile installation": `{"forge":"github","installationID":"1/../2","repo":"a/b","reviewID":"7","deliveryID":"d"}`,
		"no repository":          `{"forge":"github","installationID":"101","reviewID":"7","deliveryID":"d"}`,
		"no review":              `{"forge":"github","installationID":"101","repo":"acme/app","deliveryID":"d"}`,
		"no delivery":            `{"forge":"github","installationID":"101","repo":"acme/app","reviewID":"7"}`,
		"a wrong type":           `{"forge":1,"installationID":"101","repo":"acme/app","reviewID":"7","deliveryID":"d"}`,
	} {
		if _, err := forge.ParseEventHint([]byte(input)); !errors.Is(err, forge.ErrInvalid) {
			t.Errorf("parse %s = %v, want ErrInvalid", name, err)
		}
	}
}
