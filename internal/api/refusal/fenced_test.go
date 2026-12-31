package refusal_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func fencedDenial() (namespace.Fence, audit.Entry) {
	// fakeNamespaces would substitute version 3 if the recorder resolved the name again.
	fence := namespace.Fence{Namespace: "team", FailoverVersion: 17}
	var entry audit.Entry
	entry.At, entry.Namespace = time.Unix(1_700_000_000, 0).UTC(), fence.Namespace
	entry.Subject, entry.Action = "ana", string(identity.ActionUnitWriteForced)
	entry.Object, entry.ObjectID = "opentofu:team/web", "ws-web"
	entry.Channel, entry.Kind = audit.ChannelAPI, audit.KindChange
	entry.Outcome, entry.Reason = audit.OutcomeDenied, "change-hold.changed"
	return fence, entry
}

func TestFencedDenialsCountOnlyRepeats(t *testing.T) {
	t.Parallel()
	store, failures := newFakeStore(nil), 0
	rec := newRecorder(t, store, longLimiter(), &failures)
	sink := rec.FencedDenials()
	fence, first := fencedDenial()
	otherReason, otherPerson, success := first, first, first
	otherReason.Reason = "change-hold.in-use"
	otherPerson.Subject = "bo"
	success.Outcome = audit.OutcomeSuccess

	var none audit.Entry
	for i, tc := range []struct{ entry, want audit.Entry }{
		{first, first},
		{first, none},
		{otherReason, otherReason},
		{first, none},
		{otherPerson, otherPerson},
		{success, success},
		{success, success},
	} {
		saved, err := sink.Append(t.Context(), fence, tc.entry)
		if err != nil || store.fenceSeen != fence {
			t.Fatalf("append %d: error %v, fence %+v, want %+v", i, err, store.fenceSeen, fence)
		}
		if !reflect.DeepEqual(saved, tc.want) {
			t.Fatalf("append %d: got %+v, want %+v", i, saved, tc.want)
		}
	}
	want := []audit.Entry{first, otherReason, otherPerson, success, success}
	if !reflect.DeepEqual(store.entries, want) {
		t.Fatalf("stored entries before flush: %+v", store.entries)
	}
	rec.Flush(t.Context())
	if len(store.entries) != 6 {
		t.Fatalf("got %d entries after flush, want 6", len(store.entries))
	}
	count := store.entries[5]
	if count.Subject != first.Subject || count.Action != first.Action || count.Namespace != first.Namespace ||
		count.Outcome != audit.OutcomeDenied || !strings.HasPrefix(count.Reason, "2 further refusals") {
		t.Fatalf("wrong refusal count or scope: %+v", count)
	}
}

func TestFencedDenialsRetryAfterFailure(t *testing.T) {
	t.Parallel()
	store, failures := newFakeStore(errDiskFull), 0
	sink := newRecorder(t, store, longLimiter(), &failures).FencedDenials()
	fence, entry := fencedDenial()
	if _, err := sink.Append(t.Context(), fence, entry); !errors.Is(err, errDiskFull) {
		t.Fatalf("first append: got %v, want disk full", err)
	}
	store.failWith = nil
	saved, err := sink.Append(t.Context(), fence, entry)
	if err != nil || len(store.entries) != 1 || store.fenceSeen != fence ||
		!strings.Contains(saved.Reason, "1 further refusals") {
		t.Fatalf("retry: got %+v, error %v, fence %+v, entries %d", saved, err, store.fenceSeen, len(store.entries))
	}
}

// A failed overflow write may be the last request before shutdown. The
// server drains the limiter through a different recorder, without a retry.
func TestFencedOverflowSurvivesUntilShutdown(t *testing.T) {
	t.Parallel()
	lim := denylimit.New(denylimit.Config{
		Window: time.Hour, MaxKeys: 1, MaxFlush: 0, MaxKeysPerPrincipal: 1, Now: nil,
	})
	store, failures := newFakeStore(nil), 0
	rec := newRecorder(t, store, lim, &failures)
	deny(t, rec, request(t, "/api/x"), person("bo"), identity.NamespaceObject("team"))

	store.failWith = errDiskFull
	fence, entry := fencedDenial()
	if _, err := rec.FencedDenials().Append(t.Context(), fence, entry); err == nil || failures != 1 {
		t.Fatalf("failed aggregate append: got %v and %d failures", err, failures)
	}
	store.failWith = nil
	shutdown := newRecorder(t, store, lim, &failures)
	shutdown.Flush(t.Context())
	shutdown.Flush(t.Context())
	if len(store.entries) != 2 {
		t.Fatalf("got %d entries, want the first denial and one aggregate", len(store.entries))
	}
	count := store.entries[1]
	if count.Namespace != audit.ServerScope || count.Action != "denials:suppressed" ||
		count.Reason != denylimit.OverflowReason(1) {
		t.Fatalf("missing overflow denial: %+v", count)
	}
}
