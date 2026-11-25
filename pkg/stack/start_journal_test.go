package stack_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// TestStartByPreviewStoresJournalVersionZero checks that StartBy stores and
// returns journal version 0 for a preview and a dry run, and keeps the
// offered version for a mutating update (ADR 43, decision 1.5).
func TestStartByPreviewStoresJournalVersionZero(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	ns := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           now,
		Name:                "acme",
		PrimaryInstallation: "local",
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}

	namespaces := &startTestNamespaces{ns: ns}
	store := newMemUpdates()

	svc, err := stack.NewService(stack.Config{
		Store:       store,
		Namespaces:  namespaces,
		Now:         func() time.Time { return now },
		State:       &stubState{},
		Retention:   0,
		ManualLocks: nil,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	ctx := context.Background()
	ref, err := stack.ParseRef("acme", "web", "prod")
	if err != nil {
		t.Fatalf("parse ref: %v", err)
	}

	tests := []struct {
		name           string
		plan           stack.Plan
		offeredVersion int64
		wantVersion    int64
	}{
		{
			name:           "a preview stores journal version 0",
			plan:           stack.Plan{Kind: stack.KindPreview, DryRun: false, CreatedBy: "", RestoredFrom: 0, GitHead: ""},
			offeredVersion: 2,
			wantVersion:    0,
		},
		{
			name:           "a dry run update stores journal version 0",
			plan:           stack.Plan{Kind: stack.KindUpdate, DryRun: true, CreatedBy: "", RestoredFrom: 0, GitHead: ""},
			offeredVersion: 2,
			wantVersion:    0,
		},
		{
			name:           "a mutating update keeps the offered journal version",
			plan:           stack.Plan{Kind: stack.KindUpdate, DryRun: false, CreatedBy: "", RestoredFrom: 0, GitHead: ""},
			offeredVersion: 2,
			wantVersion:    2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			u, err := svc.Create(ctx, ref, tc.plan)
			if err != nil {
				t.Fatalf("create: %v", err)
			}

			started, err := svc.StartBy(ctx, ref, u.ID, stack.StartedBy{TokenID: "", JobID: ""}, tc.offeredVersion)
			if err != nil {
				t.Fatalf("start: %v", err)
			}

			if started.Update.JournalVersion != tc.wantVersion {
				t.Fatalf("started journal version = %d, want %d", started.Update.JournalVersion, tc.wantVersion)
			}
		})
	}
}

// startTestNamespaces is a namespace.Store holding one namespace for the
// StartBy test.
type startTestNamespaces struct {
	ns namespace.Namespace
}

func (m *startTestNamespaces) CreateNamespace(context.Context, namespace.Namespace) error {
	return namespace.ErrAlreadyExists
}

func (m *startTestNamespaces) GetNamespace(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	if name != m.ns.Name {
		return namespace.Namespace{}, namespace.ErrNotFound
	}

	return m.ns, nil
}

func (m *startTestNamespaces) ListNamespaces(_ context.Context) ([]namespace.Namespace, error) {
	return []namespace.Namespace{m.ns}, nil
}

func (m *startTestNamespaces) Ping(context.Context) error {
	return nil
}

func (m *startTestNamespaces) SetOverrides(context.Context, namespace.Name, namespace.Overrides, namespace.Fence) error {
	return nil
}

// stubState is a minimal stack.State implementation for testing StartBy.
type stubState struct{}

func (s *stubState) Latest(ctx context.Context, ref stack.Ref) (stack.Checkpoint, error) {
	return stack.Checkpoint{}, stack.ErrNotFound
}

func (s *stubState) Get(ctx context.Context, ref stack.Ref, version int64) (stack.Checkpoint, error) {
	return stack.Checkpoint{}, stack.ErrNotFound
}

func (s *stubState) List(ctx context.Context, ref stack.Ref) ([]stack.StateVersion, error) {
	return nil, nil
}

func (s *stubState) Save(ctx context.Context, cp stack.Checkpoint) error {
	return nil
}

func (s *stubState) MarkSuperseded(ctx context.Context, ref stack.Ref, version int64, blobKey string, blobSize int64, blobMD5 [16]byte) error {
	return nil
}

func (s *stubState) Delete(ctx context.Context, ref stack.Ref, version int64) error {
	return nil
}

func (s *stubState) Restore(ctx context.Context, ref stack.Ref, version int64) (stack.Checkpoint, error) {
	return stack.Checkpoint{}, stack.ErrNotFound
}

func (s *stubState) Exported(ctx context.Context, ref stack.Ref) (stack.Checkpoint, error) {
	return stack.Checkpoint{}, stack.ErrNotFound
}

func (s *stubState) Diff(ctx context.Context, ref stack.Ref, at stack.StateAt) (stack.Diff, error) {
	return stack.Diff{}, nil
}

func (s *stubState) Close() error {
	return nil
}
