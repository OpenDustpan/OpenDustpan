package requesttest

import (
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Publish publishes version 1 of the blueprint of the fixture in the namespace
// of fence. Each document of the fixture pins it.
func Publish(t *testing.T, store selfservice.BlueprintStore, fence namespace.Fence) {
	t.Helper()

	var b selfservice.Blueprint

	b.Name, b.Title, b.Tool, b.SchemaVersion = blueprint, "PostgreSQL", tool, 1
	b.UnitName = "'databases/' + request.name"
	b.Program.Module = &selfservice.Module{
		Source: "registry.example.com/platform/postgres/aws", Version: "2.4.1", Connection: "", Repository: "",
		Directory: "", Revision: "",
	}
	b.Delivery.Default = selfservice.HomeOpenDustpan
	b.Delivery.Homes = []selfservice.HomeKind{selfservice.HomeOpenDustpan}

	entries := []audit.Entry{entry(fence.Namespace)}

	draft, err := store.PutDraft(t.Context(), b, 0, fence, entries)
	if err != nil {
		t.Fatalf("PutDraft() = %v, want nil", err)
	}

	_, err = store.Publish(t.Context(), selfservice.Publication{
		At: at(), Ref: selfservice.BlueprintRef{Namespace: fence.Namespace, Name: blueprint}, By: "platform",
		Blueprint: b, DraftVersion: draft,
	}, fence, entries)
	if err != nil {
		t.Fatalf("Publish() = %v, want nil", err)
	}
}

// testConcurrentLimit starts submits of different requests at the same time,
// with one place left. Each one reads the count in its own transaction, so only
// the lock of the namespace keeps the others out.
func testConcurrentLimit(t *testing.T, h *Harness) {
	t.Helper()

	submit(t, h, create(name))
	copies(t, h, selfservice.MaxInFlight-2, selfservice.StateQueued)

	const writers = 8

	var (
		wg   sync.WaitGroup
		errs [writers]error
		gate = make(chan struct{})
	)

	for i := range writers {
		wg.Go(func() {
			<-gate

			_, _, errs[i] = h.Requests(nil).Submit(t.Context(), create(fmt.Sprintf("writer-%d", i)), h.Fence)
		})
	}

	close(gate)
	wg.Wait()

	passed := 0

	for _, err := range errs {
		if err == nil {
			passed++

			continue
		}

		wantErr(t, "Submit(above the revisions in flight)", err, selfservice.ErrLimit)
	}

	if passed != 1 {
		t.Errorf("%d submits passed, want 1", passed)
	}
}

// testMaintenance proves that no write passes while a restore can swap the
// tables.
func testMaintenance(t *testing.T, h *Harness) {
	t.Helper()

	req, _ := submit(t, h, create(name))
	exec(t, h, `UPDATE installation SET state = 'maintenance' WHERE id = 1`)

	_, _, err := h.Requests(nil).Submit(t.Context(), create("second"), h.Fence)
	wantErr(t, "Submit(maintenance)", err, maintenance.ErrInMaintenance)

	_, err = h.Requests(nil).Change(
		t.Context(), move(&req, selfservice.StateRunning), h.Fence, []audit.Entry{entry(Ours)},
	)
	wantErr(t, "Change(maintenance)", err, maintenance.ErrInMaintenance)
}

func testStarts(t *testing.T, h *Harness) {
	t.Helper()

	starts, stop := h.Starts([]durable.Kind{selfservice.KindStart})
	defer stop()

	submit(t, h, create(name))

	select {
	case <-starts:
	case <-time.After(10 * time.Second):
		t.Error("the commit of a submit woke no worker")
	}
}

// InFlight are the requests of a backup that a restore brings back into the
// database that it comes from.
type InFlight struct {
	// create has a create in flight, and next has a last revision that ended.
	create, next selfservice.Request
}

// SeedInFlight stores the requests of InFlight.
func SeedInFlight(t *testing.T, store selfservice.Store, fence namespace.Fence) InFlight {
	t.Helper()

	first := Seed(t, store, fence)

	s := create("next")
	s.Revision.Operation = selfservice.OperationNone

	next, _, err := store.Submit(t.Context(), s, fence)
	if err != nil {
		t.Fatalf("Submit(next) = %v, want nil", err)
	}

	return InFlight{create: first, next: end(t, store, &next, fence)}
}

func end(
	t *testing.T, store selfservice.Store, req *selfservice.Request, fence namespace.Fence,
) selfservice.Request {
	t.Helper()

	_, err := store.Change(t.Context(), move(req, selfservice.StateFailed), fence, []audit.Entry{entry(Ours)})
	if err != nil {
		t.Fatalf("Change(%s) = %v, want nil", req.Ref, err)
	}

	got, err := store.Get(t.Context(), req.Ref)
	if err != nil {
		t.Fatalf("Get(%s) = %v, want nil", req.Ref, err)
	}

	return got
}

// WorkAfterBackup ends the create, submits the second revision of next, and
// ends each durable operation of both.
func (f *InFlight) WorkAfterBackup(
	t *testing.T, store selfservice.Store, ops durable.Store, fence namespace.Fence,
) {
	t.Helper()

	end(t, store, &f.create, fence)

	if _, _, err := store.Submit(t.Context(), f.second(), fence); err != nil {
		t.Fatalf("Submit(the second revision) = %v, want nil", err)
	}

	for _, kind := range []durable.Kind{selfservice.KindStart, selfservice.KindQuota} {
		found, err := ops.List(t.Context(), durable.Filter{Kind: kind, States: nil, Limit: 0})
		if err != nil || len(found) == 0 {
			t.Fatalf("List(%s) = %d operations, %v, want some", kind, len(found), err)
		}

		for i := range found {
			if err := ops.Cancel(t.Context(), found[i].ID); err != nil {
				t.Fatalf("Cancel(%s) = %v, want nil", found[i].Key, err)
			}
		}
	}
}

// CheckRestored checks that the restored requests are the ones of the backup,
// and that no write takes an operation that ended after the backup.
func (f *InFlight) CheckRestored(t *testing.T, store selfservice.Store, fence namespace.Fence) {
	t.Helper()

	for _, want := range []*selfservice.Request{&f.create, &f.next} {
		got, err := store.Get(t.Context(), want.Ref)
		if err != nil || !reflect.DeepEqual(got, *want) {
			t.Fatalf("Get() after the restore = %+v, %v, want %+v", got, err, *want)
		}
	}

	_, err := store.Change(
		t.Context(), move(&f.create, selfservice.StateFailed), fence, []audit.Entry{entry(Ours)},
	)
	wantErr(t, "Change(a create whose quota operation ended)", err, durable.ErrFinished)

	rev, err := store.Revision(t.Context(), f.create.ID, 1)
	if err != nil || rev.State != selfservice.StateAccepted {
		t.Errorf("Revision() after the refusal = %s, %v, want accepted", rev.State, err)
	}

	_, _, err = store.Submit(t.Context(), f.second(), fence)
	wantErr(t, "Submit(a revision whose start operation ended)", err, durable.ErrFinished)

	if got, getErr := store.Get(t.Context(), f.next.Ref); getErr != nil || got.Last != 1 {
		t.Errorf("Get() after the refusal = last %d, %v, want 1", got.Last, getErr)
	}
}

// second is the second revision of the request next.
func (f *InFlight) second() *selfservice.Submission {
	s := create("next")
	s.Request, s.Revision.Operation = f.next, selfservice.OperationNone

	return s
}
