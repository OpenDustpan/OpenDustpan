package postgres_test

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/history/historytest"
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

		return open(t, base)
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
			AuditHash: "", Blobs: tc.blobs, Targets: nil,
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
		AuditHash: "", Blobs: nil, Targets: nil,
	}, []string{"dir:/backups"}, acme)
	if err != nil {
		t.Fatalf("append for the finish case: %v", err)
	}

	err = s.FinishShred(t.Context(), stored.ID, history.LiveTarget, at.Add(time.Hour), other)
	if !errors.Is(err, history.ErrRedactionNotFound) {
		t.Fatalf("finish under another namespace err = %v, want ErrRedactionNotFound", err)
	}

	got, err := s.GetRedaction(t.Context(), "acme", stored.ID)
	if err != nil || !got.Pending() {
		t.Fatalf("the target after a finish under another namespace = %+v, %v, want pending", got, err)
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
