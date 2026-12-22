package stack_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// acceptAnyPlacement is a PlacedStore that makes the stack and ignores the
// placement. It stands for a store that checks nothing, so a test proves the
// check of the service alone.
type acceptAnyPlacement struct {
	stack.Store
}

func (a acceptAnyPlacement) CreateStackPlaced(
	ctx context.Context, st stack.Stack, _ stack.Placement, fence namespace.Fence,
) error {
	return a.CreateStack(ctx, st, fence)
}

// placedRecorder is a PlacedStore that records each create and does not
// delegate it to any store. It proves the check of the service alone: a
// refused create must make no call, as tagRecorder does for UpdateTags.
type placedRecorder struct {
	stack.Store

	mu      sync.Mutex
	creates int
	// last is the stack and the placement of the last placed create.
	last     stack.Stack
	lastPlan stack.Placement
}

func (r *placedRecorder) CreateStack(context.Context, stack.Stack, namespace.Fence) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.creates++

	return nil
}

func (r *placedRecorder) CreateStackPlaced(
	_ context.Context,
	st stack.Stack,
	p stack.Placement,
	_ namespace.Fence,
) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.creates++
	r.last, r.lastPlan = st, p

	return nil
}

func (r *placedRecorder) GetStack(context.Context, stack.Ref) (stack.Stack, error) {
	var st stack.Stack

	return st, nil
}

func (r *placedRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.creates
}

// TestCreatePlacedRefusedWithoutCollection proves that CreatePlaced makes no
// stack when the placement does not name a collection in the namespace of the
// stack, even over a store that would accept any placement.
func TestCreatePlacedRefusedWithoutCollection(t *testing.T) {
	t.Parallel()

	var entry audit.Entry

	valid := stack.Placement{
		Collection:   collection.Ref{Namespace: "acme", Name: "payments"},
		CollectionID: "col-1",
		Entry:        entry,
	}

	var none stack.Placement

	var noRef collection.Ref

	tests := []struct {
		name      string
		placement stack.Placement
		wantErr   bool
	}{
		{name: "zero placement", placement: none, wantErr: true},
		{
			name:      "collection name without ID",
			placement: stack.Placement{Collection: valid.Collection, CollectionID: "", Entry: entry},
			wantErr:   true,
		},
		{
			name:      "ID without collection name",
			placement: stack.Placement{Collection: noRef, CollectionID: valid.CollectionID, Entry: entry},
			wantErr:   true,
		},
		{
			name: "collection in another namespace",
			placement: stack.Placement{
				Collection:   collection.Ref{Namespace: "other", Name: valid.Collection.Name},
				CollectionID: valid.CollectionID,
				Entry:        entry,
			},
			wantErr: true,
		},
		{name: "complete placement", placement: valid, wantErr: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			svc, ref := permissiveService(t)

			_, err := svc.CreatePlaced(t.Context(), ref, nil, tc.placement)
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("CreatePlaced = %v, want success", err)
				}

				return
			}

			requireRefused(t, svc, ref, err)
		})
	}
}

// permissiveService returns a stack service over a store that accepts any
// placement, and the reference of a stack that does not exist.
func permissiveService(t *testing.T) (*stack.Service, stack.Ref) {
	t.Helper()

	inner := wrapCrashSQL(t, nil)

	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: time.Unix(1, 0), Name: "acme", PrimaryInstallation: "eu-west",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := inner.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	namespaces, err := namespace.NewService(namespace.Config{Store: inner, Now: nil, Installation: "eu-west"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	svc, err := stack.NewService(stack.Config{
		Store: acceptAnyPlacement{Store: inner}, Namespaces: namespaces, Now: nil, State: nil,
		Retention: 0, ManualLocks: nil, JobWrites: nil,
	})
	if err != nil {
		t.Fatalf("stack service: %v", err)
	}

	ref, err := stack.ParseRef("acme", "web", "prod")
	if err != nil {
		t.Fatalf("parse ref: %v", err)
	}

	return svc, ref
}

// recordingPlacedService returns a service over a placedRecorder, so that a
// test sees every create call that the service lets through.
func recordingPlacedService(t *testing.T) (*stack.Service, *placedRecorder, stack.Ref) {
	t.Helper()

	inner, _ := openCrashSQL(t, nil)

	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: time.Unix(1, 0), Name: "acme", PrimaryInstallation: "eu-west",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := inner.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	namespaces, err := namespace.NewService(namespace.Config{Store: inner, Now: nil, Installation: "eu-west"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	var (
		noStack     stack.Stack
		noPlacement stack.Placement
	)

	rec := &placedRecorder{Store: inner, mu: sync.Mutex{}, creates: 0, last: noStack, lastPlan: noPlacement}

	svc, err := stack.NewService(stack.Config{
		Store: rec, Namespaces: namespaces, Now: nil, State: nil, Retention: 0, ManualLocks: nil, JobWrites: nil,
	})
	if err != nil {
		t.Fatalf("stack service: %v", err)
	}

	ref, err := stack.ParseRef("acme", "web", "prod")
	if err != nil {
		t.Fatalf("parse ref: %v", err)
	}

	return svc, rec, ref
}

// requireRefused fails the test unless err is collection.ErrNoCollection and
// the stack ref does not exist.
func requireRefused(t *testing.T, svc *stack.Service, ref stack.Ref, err error) {
	t.Helper()

	if !errors.Is(err, collection.ErrNoCollection) {
		t.Fatalf("CreatePlaced = %v, want collection.ErrNoCollection", err)
	}

	if _, getErr := svc.Get(t.Context(), ref); !errors.Is(getErr, stack.ErrNotFound) {
		t.Fatalf("Get after the refused create = %v, want stack.ErrNotFound", getErr)
	}
}

// TestCreatePlacedNeedsAPlacedStore proves that a store that cannot make a
// stack and its membership in one transaction makes no stack: the service
// fails closed with ErrPlacementUnsupported and does not fall back to a stack
// with no collection. The fault wrapper does not serve the PlacedStore port.
func TestCreatePlacedNeedsAPlacedStore(t *testing.T) {
	t.Parallel()

	st := wrapCrashSQL(t, nil)

	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: time.Unix(1, 0), Name: "acme", PrimaryInstallation: "eu-west",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := st.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	namespaces, err := namespace.NewService(namespace.Config{Store: st, Now: nil, Installation: "eu-west"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	svc, err := stack.NewService(stack.Config{
		Store: st, Namespaces: namespaces, Now: nil, State: nil, Retention: 0, ManualLocks: nil, JobWrites: nil,
	})
	if err != nil {
		t.Fatalf("stack service: %v", err)
	}

	ref, err := stack.ParseRef("acme", "web", "prod")
	if err != nil {
		t.Fatalf("parse ref: %v", err)
	}

	var entry audit.Entry

	p := stack.Placement{
		Collection:   collection.Ref{Namespace: "acme", Name: "payments"},
		CollectionID: "col-1",
		Entry:        entry,
	}

	if _, err = svc.CreatePlaced(t.Context(), ref, nil, p); !errors.Is(err, stack.ErrPlacementUnsupported) {
		t.Fatalf("CreatePlaced = %v, want ErrPlacementUnsupported", err)
	}

	if _, err = svc.Get(t.Context(), ref); !errors.Is(err, stack.ErrNotFound) {
		t.Fatalf("Get after the refusal = %v, want ErrNotFound", err)
	}
}

// TestCreatePlacedEntryNamesTheStackID proves that the service gives the
// store a create entry that names the stable ID of the new stack and the time
// of the create, so the entry still names the stack after a rename. The test
// fails when the service stops setting the ID.
func TestCreatePlacedEntryNamesTheStackID(t *testing.T) {
	t.Parallel()

	svc, rec, ref := recordingPlacedService(t)

	var entry audit.Entry

	entry.ObjectID = "stk-from-the-caller"

	p := stack.Placement{
		Collection: collection.Ref{Namespace: "acme", Name: "payments"}, CollectionID: "col-1", Entry: entry,
	}

	if _, err := svc.CreatePlaced(t.Context(), ref, nil, p); err != nil {
		t.Fatalf("CreatePlaced = %v", err)
	}

	rec.mu.Lock()
	defer rec.mu.Unlock()

	if rec.last.ID == "" || rec.lastPlan.Entry.ObjectID != rec.last.ID.String() {
		t.Fatalf("create entry object ID = %q, want the stack ID %q", rec.lastPlan.Entry.ObjectID, rec.last.ID)
	}

	if !rec.lastPlan.Entry.At.Equal(rec.last.CreatedAt) {
		t.Fatalf("create entry time = %v, want the create time %v", rec.lastPlan.Entry.At, rec.last.CreatedAt)
	}
}
