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

// eventPlanner is the form of a planner.
type eventPlanner = func(forge.Event, forge.Kind, string) (durable.StartRequest, bool, error)

// planOf returns a planner that starts one operation of kind with the ID of the
// review request as its input. It sets a key, which the service replaces.
func planOf(kind durable.Kind, version int) eventPlanner {
	return func(ev forge.Event, _ forge.Kind, _ string) (durable.StartRequest, bool, error) {
		var req durable.StartRequest

		req.Key, req.Kind, req.Version, req.Input = "a key of the planner", kind, version, []byte(ev.ReviewID)

		return req, true, nil
	}
}

// planNothing is a planner that needs no operation.
func planNothing(forge.Event, forge.Kind, string) (durable.StartRequest, bool, error) {
	var none durable.StartRequest

	return none, false, nil
}

const eventOpKind = "git-host-event.review"

var errPlan = errors.New("the planner cannot plan")

// planned returns a rig whose service has planner for a review event, and the
// hook ID.
func planned(t *testing.T, planner eventPlanner) (*rig, string) {
	t.Helper()

	r := newRigWith(t, map[forge.EventKind]eventPlanner{forge.EventReview: planner})
	view := r.register(t)
	r.assign(t, "101", "acme")

	return r, view.HookID
}

func TestReceiveEventStartsTheOperationOfItsPlanner(t *testing.T) {
	t.Parallel()
	r, hook := planned(t, planOf(eventOpKind, 2))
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

	if string(start.Input) != "7" {
		t.Fatalf("input = %q, want the one of the planner", start.Input)
	}
}

// TestThePlannerGetsTheAddressOfTheRegistration proves that a planner reads the
// kind and the address of the Git host from the registration that verified the
// event.
func TestThePlannerGetsTheAddressOfTheRegistration(t *testing.T) {
	t.Parallel()

	var (
		got     forge.Event
		kind    forge.Kind
		address string
	)

	r, hook := planned(t, func(ev forge.Event, k forge.Kind, a string) (durable.StartRequest, bool, error) {
		got, kind, address = ev, k, a

		return planNothing(ev, k, a)
	})

	if _, err := r.svc.ReceiveEvent(t.Context(), hook, request(secretCanary)); err != nil {
		t.Fatalf("receive: %v", err)
	}

	reg := r.registration(t)
	if kind != reg.Kind || address != reg.BaseURL || address == "" || got.Repo != "acme/app" {
		t.Fatalf("the planner got %+v, %q, %q, want the kind and the address of the registration", got, kind, address)
	}
}

func TestReceiveEventOfAKindWithNoPlannerStartsNothing(t *testing.T) {
	t.Parallel()
	r, hook := planned(t, planOf(eventOpKind, 0))

	if _, err := r.svc.ReceiveEvent(t.Context(), hook, request(secretCanary, "Kind", "ping")); err != nil {
		t.Fatalf("receive: %v", err)
	}

	if len(r.store.receipts) != 1 || r.store.receipts[0].Start != nil {
		t.Fatalf("receipts = %+v, want one receipt with no operation", r.store.receipts)
	}
}

func TestReceiveEventThatThePlannerSkipsStartsNothing(t *testing.T) {
	t.Parallel()
	r, hook := planned(t, planNothing)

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

	for name, planner := range map[string]eventPlanner{
		"the planner fails": func(forge.Event, forge.Kind, string) (durable.StartRequest, bool, error) {
			var none durable.StartRequest

			return none, false, errPlan
		},
		"the operation has no kind":       planOf("", 0),
		"the operation has a bad version": planOf(eventOpKind, -1),
		"the input is too large": func(forge.Event, forge.Kind, string) (durable.StartRequest, bool, error) {
			var req durable.StartRequest

			req.Kind, req.Input = eventOpKind, make([]byte, forge.MaxEventInputBytes+1)

			return req, true, nil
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
	r, hook := planned(t, func(ev forge.Event, kind forge.Kind, address string) (durable.StartRequest, bool, error) {
		t.Error("the planner got an event that a check refuses")

		return planNothing(ev, kind, address)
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
			EventPlanners: map[forge.EventKind]eventPlanner{forge.EventReview: planOf(eventOpKind, 0)},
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

// TestReceiveEventThatWasHandledSaysSo proves that a delivery whose operation
// exists already, and whose receipt expired, has its own reason. An operator
// sees that the delivery had no effect.
func TestReceiveEventThatWasHandledSaysSo(t *testing.T) {
	t.Parallel()
	r, hook := planned(t, planOf(eventOpKind, 0))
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
		planners map[forge.EventKind]eventPlanner
		want     error
	}{
		"no planner": {
			planners: map[forge.EventKind]eventPlanner{forge.EventReview: nil}, want: forge.ErrMissingDependency,
		},
		"a ping": {
			planners: map[forge.EventKind]eventPlanner{forge.EventPing: planOf(eventOpKind, 0)},
			want:     forge.ErrInvalid,
		},
		"an unknown kind": {
			planners: map[forge.EventKind]eventPlanner{"nope": planOf(eventOpKind, 0)},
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
