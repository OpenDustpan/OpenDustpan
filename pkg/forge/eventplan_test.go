package forge_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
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
	r, hook := planned(t, forge.HintPlanner(eventOpKind, 2))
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
		Forge:          forge.KindGitHub,
		APIAddress:     apiURL,
		InstallationID: "101",
		RepoID:         "44",
		Repo:           "acme/app",
		ReviewID:       "7",
		DeliveryID:     "delivery-1",
	}
	if hint != want {
		t.Fatalf("hint = %+v, want %+v", hint, want)
	}
}

// TestThePlannerGetsTheAddressOfTheRegistration proves that a planner reads the
// kind and the address of the Git host from the registration that verified the
// event.
func TestThePlannerGetsTheAddressOfTheRegistration(t *testing.T) {
	t.Parallel()

	var got forge.VerifiedEvent

	r, hook := planned(t, func(ev forge.VerifiedEvent) (forge.EventOperation, bool, error) {
		got = ev

		return forge.EventOperation{Kind: "", Version: 0, Input: nil}, false, nil
	})

	if _, err := r.svc.ReceiveEvent(t.Context(), hook, request(secretCanary)); err != nil {
		t.Fatalf("receive: %v", err)
	}

	reg := r.registration(t)
	if got.Forge != reg.Kind || got.APIAddress != reg.BaseURL || got.APIAddress == "" || got.Repo != "acme/app" {
		t.Fatalf("the planner got %+v, want the kind and the address of the registration", got)
	}
}

func TestReceiveEventOfAKindWithNoPlannerStartsNothing(t *testing.T) {
	t.Parallel()
	r, hook := planned(t, forge.HintPlanner(eventOpKind, 0))

	if _, err := r.svc.ReceiveEvent(t.Context(), hook, request(secretCanary, "Kind", "ping")); err != nil {
		t.Fatalf("receive: %v", err)
	}

	if len(r.store.receipts) != 1 || r.store.receipts[0].Start != nil {
		t.Fatalf("receipts = %+v, want one receipt with no operation", r.store.receipts)
	}
}

func TestReceiveEventThatThePlannerSkipsStartsNothing(t *testing.T) {
	t.Parallel()
	r, hook := planned(t, func(forge.VerifiedEvent) (forge.EventOperation, bool, error) {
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
		"the planner fails": func(forge.VerifiedEvent) (forge.EventOperation, bool, error) {
			return forge.EventOperation{Kind: "", Version: 0, Input: nil}, false, errPlan
		},
		"the operation has no kind": func(forge.VerifiedEvent) (forge.EventOperation, bool, error) {
			return forge.EventOperation{Kind: "", Version: 0, Input: nil}, true, nil
		},
		"the operation has a bad version": func(forge.VerifiedEvent) (forge.EventOperation, bool, error) {
			return forge.EventOperation{Kind: eventOpKind, Version: -1, Input: nil}, true, nil
		},
		"the input is too large": func(forge.VerifiedEvent) (forge.EventOperation, bool, error) {
			big := make([]byte, forge.MaxEventInputBytes+1)

			return forge.EventOperation{Kind: eventOpKind, Version: 0, Input: big}, true, nil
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
	r, hook := planned(t, func(forge.VerifiedEvent) (forge.EventOperation, bool, error) {
		t.Error("the planner got an event that a check refuses")

		return forge.EventOperation{Kind: "", Version: 0, Input: nil}, false, nil
	})

	_, err := r.svc.ReceiveEvent(t.Context(), hook, request("a secret that the registration does not hold"))
	wantRefusal(t, err, forge.EventReasonSignature)

	_, err = r.svc.ReceiveEvent(t.Context(), hook, request(secretCanary, "Install", "999"))
	wantRefusal(t, err, forge.EventReasonNotAssigned)

	n := r.ns["acme"]
	n.PrimaryInstallation = "us-east"
	r.ns["acme"] = n

	_, err = r.svc.ReceiveEvent(t.Context(), hook, request(secretCanary))
	wantRefusal(t, err, forge.EventReasonNotPrimary)
}

// TestHintPlannerRefusesAnEventWithNoObject proves that no operation starts that
// could never read its input.
func TestHintPlannerRefusesAnEventWithNoObject(t *testing.T) {
	t.Parallel()

	var ev forge.VerifiedEvent

	ev.Forge, ev.APIAddress, ev.InstallationID, ev.DeliveryID = forge.KindGitHub, apiURL, "101", "d-1"

	if _, needed, err := forge.HintPlanner(eventOpKind, 0)(ev); needed || !errors.Is(err, forge.ErrInvalid) {
		t.Fatalf("plan = %t, %v, want ErrInvalid", needed, err)
	}
}

// TestARefusalOfTheStoreLogsItsStep proves that the log tells a fault of the
// configuration from a store that does not answer, with no text of the event.
func TestARefusalOfTheStoreLogsItsStep(t *testing.T) {
	t.Parallel()

	for want, cause := range map[string]error{
		"start-key-conflict": fmt.Errorf("start: %w", durable.ErrKeyConflict), "record": errPlan,
	} {
		r := newRig(t)
		hook := r.register(t).HookID
		r.assign(t, "101", "acme")
		r.store.receiptErr = cause

		var buf bytes.Buffer

		svc, err := forge.NewService(forge.Config{
			EventPlanners: map[forge.EventKind]forge.EventPlanner{forge.EventReview: forge.HintPlanner(eventOpKind, 0)},
			Store:         r.store, Namespaces: r.ns, Secrets: r.sealer, Audit: r.audit,
			Openers: []forge.Opener{r.opener}, CheckURL: testCheckURL, OnAuditFailure: nil, OnRefused: nil,
			CheckLimits: nil, Logger: slog.New(slog.NewJSONHandler(&buf, nil)),
			Now: func() time.Time { return time.UnixMilli(r.clock.Load()) },
		})
		if err != nil {
			t.Fatalf("new service: %v", err)
		}

		_, err = svc.ReceiveEvent(t.Context(), hook, request(secretCanary))
		wantRefusal(t, err, forge.EventReasonOther)

		records := logRecords(t, &buf)
		if len(records) != 1 || records[0]["step"] != want || strings.Contains(buf.String(), "acme/app") {
			t.Fatalf("log = %s, want one line with the step %s and no repository", buf.String(), want)
		}
	}
}

// goodHint is the encoding of one hint.
const goodHint = `{"forge":"github","apiAddress":"https://api.github.com","installationID":"101","repoID":"44","repo":"acme/app",` +
	`"reviewID":"7","deliveryID":"d-1"}`

func TestParseEventHintRefusesHostileInput(t *testing.T) {
	t.Parallel()

	if _, err := forge.ParseEventHint([]byte(goodHint)); err != nil {
		t.Fatalf("parse a good hint: %v", err)
	}

	swap := func(old, replacement string) string { return strings.Replace(goodHint, old, replacement, 1) }

	for name, input := range map[string]string{
		"empty":                     "",
		"null":                      "null",
		"a list":                    "[]",
		"an unknown field":          swap(`"d-1"}`, `"d-1","extra":1}`),
		"two values":                goodHint + goodHint,
		"a field twice":             swap(`"repoID"`, `"installationID":"102","repoID"`),
		"a field in other letters":  swap(`"forge"`, `"FORGE"`),
		"no forge":                  swap(`"forge":"github",`, ""),
		"an unknown forge":          swap(`"github"`, `"nope"`),
		"a wrong type":              swap(`"github"`, "1"),
		"no address":                swap(`"apiAddress":"https://api.github.com",`, ""),
		"a plain address":           swap("https:", "http:"),
		"an address with a user":    swap("https://", "https://a@"),
		"no installation":           swap(`"installationID":"101",`, ""),
		"a hostile installation":    swap(`"101"`, `"1/../2"`),
		"no repository ID":          swap(`"repoID":"44",`, ""),
		"a hostile repository ID":   swap(`"44"`, `"44?x"`),
		"no repository":             swap(`"repo":"acme/app",`, ""),
		"a repository with a query": swap("acme/app", "acme/app?x"),
		"a repository with dots":    swap("acme/app", "../app"),
		"a repository that is long": swap("acme/app", "acme/"+strings.Repeat("a", 300)),
		"no review":                 swap(`"reviewID":"7",`, ""),
		"a hostile review":          swap(`"7"`, `"7/../8"`),
		"no delivery":               swap(`,"deliveryID":"d-1"`, ""),
		"a delivery with a newline": swap("d-1", `d\n1`),
		"a delivery that is long":   swap("d-1", strings.Repeat("d", 300)),
		"an input that is large":    goodHint + strings.Repeat(" ", forge.MaxEventInputBytes),
	} {
		if _, err := forge.ParseEventHint([]byte(input)); !errors.Is(err, forge.ErrInvalid) {
			t.Errorf("parse %s = %v, want ErrInvalid", name, err)
		}
	}
}

// TestReceiveEventThatWasHandledSaysSo proves that a delivery whose operation
// exists already, and whose receipt expired, has its own reason. An operator
// sees that the delivery had no effect.
func TestReceiveEventThatWasHandledSaysSo(t *testing.T) {
	t.Parallel()
	r, hook := planned(t, forge.HintPlanner(eventOpKind, 0))
	r.store.receiptErr = forge.ErrEventHandled

	_, err := r.svc.ReceiveEvent(t.Context(), hook, request(secretCanary))
	wantRefusal(t, err, forge.EventReasonHandled)
}

// TestNewServiceRefusesAPlannerThatCannotRun proves that a wrong configuration
// stops the start of the server, and does not lose the effect of each event.
func TestNewServiceRefusesAPlannerThatCannotRun(t *testing.T) {
	t.Parallel()
	r := newRig(t)

	for name, tc := range map[string]struct {
		planners map[forge.EventKind]forge.EventPlanner
		want     error
	}{
		"no planner": {
			planners: map[forge.EventKind]forge.EventPlanner{forge.EventReview: nil}, want: forge.ErrMissingDependency,
		},
		"a ping": {
			planners: map[forge.EventKind]forge.EventPlanner{forge.EventPing: forge.HintPlanner(eventOpKind, 0)},
			want:     forge.ErrInvalid,
		},
		"an unknown kind": {
			planners: map[forge.EventKind]forge.EventPlanner{"nope": forge.HintPlanner(eventOpKind, 0)},
			want:     forge.ErrInvalid,
		},
	} {
		_, err := forge.NewService(forge.Config{
			EventPlanners: tc.planners,
			Store:         r.store, Namespaces: newNamespaces("acme"), Secrets: r.sealer, Audit: r.audit,
			Openers: []forge.Opener{r.opener}, CheckURL: testCheckURL, OnAuditFailure: nil, OnRefused: nil,
			CheckLimits: nil, Logger: nil, Now: nil,
		})
		if !errors.Is(err, tc.want) {
			t.Errorf("new service with %s = %v, want %v", name, err, tc.want)
		}
	}
}
