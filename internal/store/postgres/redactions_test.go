package postgres_test

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/history/historytest"
	"opendustpan.org/opendustpan/internal/historyshredsvc"
	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

func TestRedactionConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	historytest.RunRedactions(t, func(t *testing.T) historytest.RedactionStore {
		t.Helper()

		s := open(t, base)

		return &redactionStoreFixture{Store: s, jobs: s.Jobs()}
	})
}

// TestRedactionRefusesHostileInput sends hostile records and names to the SQL
// adapter directly. Each refused append leaves no record, and a finish under the
// fence of another namespace finds no record of this namespace.
func TestRedactionRefusesHostileInput(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	s := open(t, base)
	acme := createRedactionNamespace(t, s, "acme")
	other := createRedactionNamespace(t, s, "other")
	at := time.Date(2026, time.October, 17, 9, 0, 0, 0, time.UTC)

	cases := []struct {
		fence   namespace.Fence
		name    string
		targets []string
		blobs   []blob.Key
		want    error
	}{
		{
			name: "the live target named as a backup target", targets: []string{history.LiveTarget},
			blobs: nil, fence: acme, want: history.ErrInvalidRedaction,
		},
		{
			name: "an empty target name", targets: []string{""},
			blobs: nil, fence: acme, want: history.ErrInvalidRedaction,
		},
		{
			name: "a target named twice", targets: []string{"dir:/a", "dir:/a"},
			blobs: nil, fence: acme, want: history.ErrInvalidRedaction,
		},
		{
			name: "a target with a line break", targets: []string{"dir:/a\nb"},
			blobs: nil, fence: acme, want: history.ErrInvalidRedaction,
		},
		{
			name: "a target over the length limit", targets: []string{strings.Repeat("a", 513)},
			blobs: nil, fence: acme, want: history.ErrInvalidRedaction,
		},
		{
			name: "a blob key with a parent path", targets: nil, blobs: []blob.Key{"../escape"},
			fence: acme, want: history.ErrInvalidRedaction,
		},
		{name: "a fence of another namespace", targets: nil, blobs: nil, fence: other, want: namespace.ErrFenced},
	}

	for i, tc := range cases {
		item := history.ItemRef{
			Unit: history.Unit{Namespace: "acme", Tool: "opentofu", ID: "ws-hostile"},
			Kind: secret.ItemKindState,
			Item: "sv-" + string(rune('a'+i)),
		}

		r := history.Redaction{
			At: at, Item: item, ID: history.NewRedactionID(), By: history.Actor{Subject: "ana", TokenID: "", JobID: ""},
			Reason: "a password in a plain attribute", Cause: history.CauseRequest, ItemKey: secret.NewItemKeyID(),
			AuditHash: "", Blobs: tc.blobs, KeyBlobs: nil, Targets: nil,
		}

		_, err := s.AppendRedaction(t.Context(), r, tc.targets, tc.fence)
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s: append err = %v, want %v", tc.name, err, tc.want)
		}

		if _, getErr := s.RedactionOf(t.Context(), item); !errors.Is(getErr, history.ErrRedactionNotFound) {
			t.Fatalf("%s: a refused append left a record: err = %v", tc.name, getErr)
		}
	}

	stored, err := s.AppendRedaction(t.Context(), history.Redaction{
		At: at, Item: history.ItemRef{
			Unit: history.Unit{Namespace: "acme", Tool: "opentofu", ID: "ws-finish"},
			Kind: secret.ItemKindState, Item: "sv-1",
		},
		ID: history.NewRedactionID(), By: history.Actor{Subject: "ana", TokenID: "", JobID: ""},
		Reason: "a password in a plain attribute", Cause: history.CauseRequest, ItemKey: secret.NewItemKeyID(),
		AuditHash: "", Blobs: nil, KeyBlobs: nil, Targets: nil,
	}, []string{"dir:/backups"}, acme)
	if err != nil {
		t.Fatalf("append for the finish case: %v", err)
	}

	for name, shredErr := range foreignShreds(t, s, stored, at.Add(time.Hour), other) {
		if !errors.Is(shredErr, history.ErrRedactionNotFound) {
			t.Errorf("%s under another namespace err = %v, want ErrRedactionNotFound", name, shredErr)
		}
	}

	got, err := s.GetRedaction(t.Context(), "acme", stored.ID)
	if err != nil || len(got.Targets) != 2 || got.Targets[0] != historyshredsvc.PendingTarget(history.LiveTarget, at) {
		t.Fatalf("the record after a try under another namespace = %+v, %v, want no change", got, err)
	}
}

// foreignShreds calls each write of a try on the record r under the fence of
// another namespace, with a valid entry of that namespace.
func foreignShreds(
	t *testing.T, s historyshredsvc.Log, r history.Redaction, at time.Time, other namespace.Fence,
) map[string]error {
	t.Helper()

	e := historytest.ShredEntry(r)
	e.Namespace = other.Namespace

	start := historyshredsvc.Start{At: at, ID: r.ID, Target: history.LiveTarget, KeyBlobs: nil, TryID: ""}
	_, startErr := s.StartShred(t.Context(), start, e, other)

	finish := historyshredsvc.Finish{At: at, ID: r.ID, Target: history.LiveTarget, TryID: "sht-1"}
	failure := historyshredsvc.Failure{
		At: at, NextTry: time.Time{}, ID: r.ID, Target: history.LiveTarget, Reason: historyshredsvc.Unreachable,
		TryID: "", Erased: 0, Started: false,
	}

	return map[string]error{
		"start":   startErr,
		"finish":  s.FinishShred(t.Context(), finish, e, other),
		"failure": s.NoteShredFailure(t.Context(), failure, e, other),
	}
}

// TestRedactionRefusesBadPages sends a page size outside the limits directly to
// the adapter. A refused read leaves the target pending with no try.
func TestRedactionRefusesBadPages(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	s := open(t, base)
	acme := createRedactionNamespace(t, s, "acme")
	at := time.Date(2026, time.October, 17, 9, 0, 0, 0, time.UTC)
	unit := history.Unit{Namespace: "acme", Tool: "opentofu", ID: "ws-page"}

	stored, err := s.AppendRedaction(t.Context(), history.Redaction{
		At: at, Item: history.ItemRef{Unit: unit, Kind: secret.ItemKindState, Item: "sv-1"},
		ID: history.NewRedactionID(), By: history.Actor{Subject: "ana", TokenID: "", JobID: ""},
		Reason: "a password in a plain attribute", Cause: history.CauseRequest, ItemKey: secret.NewItemKeyID(),
		AuditHash: "", Blobs: nil, KeyBlobs: nil, Targets: nil,
	}, nil, acme)
	if err != nil {
		t.Fatalf("append: %v", err)
	}

	for _, limit := range []int{0, -1, jobstore.MaxRedactionPage + 1} {
		_, listErr := s.ListRedactions(t.Context(), unit, nil, limit)
		if !errors.Is(listErr, history.ErrInvalidRedaction) {
			t.Errorf("ListRedactions limit %d err = %v, want ErrInvalidRedaction", limit, listErr)
		}

		_, pendingErr := s.DueShreds(t.Context(), history.LiveTarget, at, limit)
		if !errors.Is(pendingErr, history.ErrInvalidRedaction) {
			t.Errorf("DueShreds limit %d err = %v, want ErrInvalidRedaction", limit, pendingErr)
		}
	}

	// Defense in depth: the adapter checks the time before the transaction,
	// so a zero time gives the domain error and not a driver or fence error.
	finish := historyshredsvc.Finish{At: time.Time{}, ID: stored.ID, Target: history.LiveTarget, TryID: "sht-1"}
	finishErr := s.FinishShred(t.Context(), finish, historytest.ShredEntry(stored), acme)
	if !errors.Is(finishErr, history.ErrInvalidRedaction) {
		t.Errorf("FinishShred with a zero time err = %v, want ErrInvalidRedaction", finishErr)
	}

	failure := historyshredsvc.Failure{
		At: time.Time{}, NextTry: time.Time{}, ID: stored.ID, Target: history.LiveTarget,
		Reason: historyshredsvc.Unreachable, TryID: "", Erased: 0, Started: false,
	}
	failureErr := s.NoteShredFailure(t.Context(), failure, historytest.ShredEntry(stored), acme)
	if !errors.Is(failureErr, history.ErrInvalidRedaction) {
		t.Errorf("NoteShredFailure with a zero time err = %v, want ErrInvalidRedaction", failureErr)
	}

	got, err := s.GetRedaction(t.Context(), "acme", stored.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	for _, target := range got.Targets {
		if target.State != history.ShredPending || target.Attempts != 0 {
			t.Errorf("target %s after refused writes = %+v, want pending with no try", target.Target, target)
		}
	}
}

// createRedactionNamespace creates the namespace name and returns its fence.
func createRedactionNamespace(t *testing.T, s namespace.Store, name namespace.Name) namespace.Fence {
	t.Helper()

	ns := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           time.Date(2026, time.October, 17, 9, 0, 0, 0, time.UTC),
		Name:                name,
		PrimaryInstallation: "local",
		FailoverVersion:     2,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}

	if err := s.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace %s: %v", name, err)
	}

	return namespace.Fence{Namespace: name, FailoverVersion: 2}
}
