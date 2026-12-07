package durabletest

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
)

// labelCases returns the cases of the required labels of an operation.
func labelCases() []struct {
	name string
	run  func(t *testing.T, h Harness)
} {
	return []struct {
		name string
		run  func(t *testing.T, h Harness)
	}{
		{"start and claim validate their labels", testLabelsValidate},
		{"a claim takes an operation with required labels only when it holds each label", testLabelsSubset},
		{"a takeover of an expired claim needs the required labels too", testLabelsTakeover},
	}
}

func testLabelsValidate(t *testing.T, h Harness) {
	t.Helper()

	s := h.Open(t, 0)

	tooMany := make(map[string]string, durable.MaxLabels+1)
	for i := range durable.MaxLabels + 1 {
		tooMany[fmt.Sprintf("key-%d", i)] = "v"
	}

	for name, labels := range map[string]map[string]string{
		"an empty key":                       {"": "v"},
		"more labels than durable.MaxLabels": tooMany,
	} {
		req := durable.StartRequest{Key: "k", Kind: kindA, Version: 0, Input: nil}.WithLabels(labels)
		if _, _, err := s.Start(t.Context(), req); !errors.Is(err, durable.ErrInvalid) {
			t.Errorf("Start with %s: error = %v, want ErrInvalid", name, err)
		}

		claim := claimReq(ownerA, longLease, kindA).WithLabels(labels)
		if _, err := s.Claim(t.Context(), claim); !errors.Is(err, durable.ErrInvalid) {
			t.Errorf("Claim with %s: error = %v, want ErrInvalid", name, err)
		}
	}

	ops, err := s.List(t.Context(), durable.Filter{Kind: kindA, States: nil, Limit: 0})
	if err != nil || len(ops) != 0 {
		t.Fatalf("List after the refused starts = %d operations, %v; want none", len(ops), err)
	}
}

// testLabelsSubset proves the subset match: each required label must be in
// the claim with the same value. A claim with more labels matches. An
// operation with no required labels goes to any claim.
func testLabelsSubset(t *testing.T, h Harness) {
	t.Helper()

	s := h.Open(t, 0)
	required := map[string]string{"region": "eu-west", "gpu": "yes"}

	op, _, err := s.Start(t.Context(),
		durable.StartRequest{Key: "with-labels", Kind: kindA, Version: 0, Input: nil}.WithLabels(required))
	if err != nil {
		t.Fatalf("Start with required labels: %v", err)
	}

	for name, labels := range map[string]map[string]string{
		"no labels":               nil,
		"one label of two":        {"region": "eu-west"},
		"another value":           {"region": "eu-west", "gpu": "no"},
		"a value in another case": {"region": "EU-WEST", "gpu": "yes"},
		"a key in another case":   {"Region": "eu-west", "gpu": "yes"},
	} {
		_, claimErr := s.Claim(t.Context(), claimReq(ownerA, longLease, kindA).WithLabels(labels))
		if !errors.Is(claimErr, durable.ErrNoWork) {
			t.Fatalf("Claim with %s: error = %v, want ErrNoWork", name, claimErr)
		}
	}

	pending, err := s.Get(t.Context(), op.ID)
	if err != nil || pending.State != durable.StatePending || pending.Attempt != 0 {
		t.Fatalf("operation after the claims that miss a label = %+v, %v; want pending with no attempt", pending, err)
	}

	more := map[string]string{"region": "eu-west", "gpu": "yes", "zone": "b"}

	got, err := s.Claim(t.Context(), claimReq(ownerB, longLease, kindA).WithLabels(more))
	if err != nil || got.ID != op.ID || got.Claim.Owner != ownerB {
		t.Fatalf("Claim with each label and one more = %+v, %v; want the operation for %s", got, err, ownerB)
	}

	plain := mustStart(t, s, "plain", kindA)

	got, err = s.Claim(t.Context(), claimReq(ownerA, longLease, kindA).WithLabels(more))
	if err != nil || got.ID != plain.ID {
		t.Fatalf("Claim with labels of an operation with no required labels = %+v, %v; want %s", got, err, plain.ID)
	}
}

// testLabelsTakeover proves that the labels hold for a takeover: after the
// claim of a holder expires, a claim that misses a label cannot take the
// operation over, and a claim with each label can.
func testLabelsTakeover(t *testing.T, h Harness) {
	t.Helper()

	s := h.Open(t, 0)
	required := map[string]string{"region": "eu-west"}

	op, _, err := s.Start(t.Context(),
		durable.StartRequest{Key: "k", Kind: kindA, Version: 0, Input: nil}.WithLabels(required))
	if err != nil {
		t.Fatalf("Start with required labels: %v", err)
	}

	first, err := s.Claim(t.Context(), claimReq(ownerA, shortLease, kindA).WithLabels(required))
	if err != nil || first.ID != op.ID {
		t.Fatalf("first Claim = %+v, %v; want %s", first, err, op.ID)
	}

	pause(t, time.Until(first.Claim.ExpiresAt)+shortLease)

	other := map[string]string{"region": "us-east"}

	_, err = s.Claim(t.Context(), claimReq(ownerB, longLease, kindA).WithLabels(other))
	if !errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("takeover by a claim that misses the label: error = %v, want ErrNoWork", err)
	}

	second, err := s.Claim(t.Context(), claimReq(ownerB, longLease, kindA).WithLabels(required))
	if err != nil || second.ID != op.ID || second.Claim.Token <= first.Claim.Token {
		t.Fatalf("takeover by a claim with the label = %+v, %v; want %s with a token above %d", second, err, op.ID,
			first.Claim.Token)
	}
}
