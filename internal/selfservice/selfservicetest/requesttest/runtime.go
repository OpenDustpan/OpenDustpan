package requesttest

import (
	"fmt"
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
