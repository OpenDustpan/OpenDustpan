package pulumi_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
)

// overrideResourced holds the automatic stack resource and one managed
// resource.
const overrideResourced = `{"resources":[` +
	`{"urn":"urn:pulumi:prod::web::pulumi:pulumi:Stack::web-prod","type":"pulumi:pulumi:Stack"},` +
	`{"urn":"urn:pulumi:prod::web::custom:resource:Type::res","type":"custom:resource:Type"}]}`

// overrideEmpty holds the automatic stack resource only.
const overrideEmpty = `{"resources":[` +
	`{"urn":"urn:pulumi:prod::web::pulumi:pulumi:Stack::web-prod","type":"pulumi:pulumi:Stack"}]}`

// overrideState answers one checkpoint of deployment for every stack.
type overrideState struct {
	deployment string
}

func (s overrideState) Export(_ context.Context, ref stack.Ref) (stack.Checkpoint, error) {
	return stack.Checkpoint{
		Expect:      nil,
		NamespaceID: "", StackID: "",
		SavedAt:       time.Unix(0, 0).UTC(),
		Features:      nil,
		Deployment:    []byte(s.deployment),
		Update:        "u1",
		Ref:           ref,
		Lease:         token.Digest{},
		SchemaVersion: 3,
		Sequence:      0,
		Digest:        sha256.Sum256([]byte(s.deployment)),
		Invalid:       false,
		BlobKey:       "",
		BlobSize:      0, Size: 0,
		BlobMD5: [16]byte{},

		AttemptStartedAt: time.Time{}, Origin: identity.StateOrigin{Job: "", Commit: ""},
	}, nil
}

// TestForcedDeleteOfAStackWithResourcesNeedsTheOverride is the handler layer:
// pulumi stack rm --force of a stack with resources needs unit:delete-forced.
// A caller without it gets 403, nothing is deleted, and the audit log holds
// one denied entry for unit:delete-forced.
func TestForcedDeleteOfAStackWithResourcesNeedsTheOverride(t *testing.T) {
	t.Parallel()

	log := &memAuditStore{entries: nil, err: nil, mu: sync.Mutex{}}
	handler, stores, _ := buildDeleteHandler(t, deleteFixtureOptions{
		sources:   nil,
		deleteErr: nil, audit: log, logs: io.Discard, state: overrideState{deployment: overrideResourced},
		authz: selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitDeleteForced: true}},
	})

	for _, target := range []string{
		"/api/stacks/acme/web/prod?force=true", "/api/stacks/acme/web/prod?force=1",
		"/api/stacks/acme/web/prod?force=TRUE",
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, deleteRequest(t, target))

		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "unit:delete-forced") ||
			!strings.Contains(rec.Body.String(), "pulumi destroy") {
			t.Fatalf("DELETE %s = %d %s, want 403 that names unit:delete-forced and pulumi destroy",
				target, rec.Code, rec.Body.String())
		}
	}

	if len(stores.forced)+len(stores.deleted) != 0 {
		t.Fatalf("deletes = %d forced, %d normal, want none", len(stores.forced), len(stores.deleted))
	}

	denied := deniedEntries(log)
	if len(denied) == 0 {
		t.Fatal("no denied audit entry")
	}

	for _, e := range denied {
		if e.Action != string(identity.ActionUnitDeleteForced) || e.Object != "pulumi:acme/web/prod" {
			t.Fatalf("denied entry = %s on %s, want unit:delete-forced on pulumi:acme/web/prod", e.Action, e.Object)
		}
	}
}

// overrideLimit is an authorizer with an access limit that forbids
// unit:delete-forced. It allows each other action.
type overrideLimit struct{ selectiveAuthorizer }

func (l overrideLimit) Authorize(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if action == identity.ActionUnitDeleteForced {
		return fmt.Errorf("%w: %w", identity.ErrDenied, &gate.RefusalError{
			Err: gate.ErrLimited, Record: "gdr-1", Messages: []string{"limit no-force forbids it"}, Job: nil,
		})
	}

	return l.selectiveAuthorizer.Authorize(ctx, p, action, obj)
}

// TestForcedDeleteUnderALimitNamesTheLimit proves that a caller with the action
// gets the limit and the decision record, and not the advice to ask for the action.
func TestForcedDeleteUnderALimitNamesTheLimit(t *testing.T) {
	t.Parallel()

	log := &memAuditStore{entries: nil, err: nil, mu: sync.Mutex{}}
	handler, stores, _ := buildDeleteHandler(t, deleteFixtureOptions{
		sources:   nil,
		deleteErr: nil, audit: log, logs: io.Discard, state: overrideState{deployment: overrideResourced},
		authz: overrideLimit{selectiveAuthorizer{deny: nil}},
	})

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, deleteRequest(t, "/api/stacks/acme/web/prod?force=true"))

	const want = "limit no-force forbids it (error gate.limited, decision record gdr-1)"
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("delete = %d %s, want 403 with %q", rec.Code, rec.Body, want)
	}

	if len(stores.forced)+len(stores.deleted) != 0 || len(deniedEntries(log)) != 1 {
		t.Fatalf("deletes = %d, denied entries = %d, want none and one",
			len(stores.forced)+len(stores.deleted), len(deniedEntries(log)))
	}
}

// TestForcedDeleteWithTheOverrideNamesItInTheAuditEntry checks the allowed
// path: the delete runs and its entry names unit:delete-forced.
func TestForcedDeleteWithTheOverrideNamesItInTheAuditEntry(t *testing.T) {
	t.Parallel()

	handler, stores, _ := buildDeleteHandler(t, deleteFixtureOptions{
		sources:   nil,
		deleteErr: nil, audit: nil, logs: io.Discard, state: overrideState{deployment: overrideResourced},
		authz: selectiveAuthorizer{deny: map[identity.Action]bool{}},
	})

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, deleteRequest(t, "/api/stacks/acme/web/prod?force=true"))

	if rec.Code != http.StatusNoContent || len(stores.forced) != 1 {
		t.Fatalf("DELETE = %d %s with %d forced deletes, want 204 and 1", rec.Code, rec.Body.String(),
			len(stores.forced))
	}

	if got := stores.entries[len(stores.entries)-1].Action; got != string(identity.ActionUnitDeleteForced) {
		t.Fatalf("audit action = %q, want unit:delete-forced", got)
	}
}

// TestForcedDeleteOfAnEmptyStackNeedsNoOverride checks that the override is
// asked only for a stack with resources.
func TestForcedDeleteOfAnEmptyStackNeedsNoOverride(t *testing.T) {
	t.Parallel()

	handler, stores, _ := buildDeleteHandler(t, deleteFixtureOptions{
		sources:   nil,
		deleteErr: nil, audit: nil, logs: io.Discard, state: overrideState{deployment: overrideEmpty},
		authz: selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitDeleteForced: true}},
	})

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, deleteRequest(t, "/api/stacks/acme/web/prod?force=true"))

	if rec.Code != http.StatusNoContent || len(stores.forced) != 1 {
		t.Fatalf("DELETE = %d %s, want 204", rec.Code, rec.Body.String())
	}

	if got := stores.entries[len(stores.entries)-1].Action; got != string(identity.ActionUnitManage) {
		t.Fatalf("audit action = %q, want unit:manage", got)
	}
}

// TestDeleteWithoutForceKeepsTheResourceGuard checks that the Pulumi CLI still
// reads its own text for a delete without force.
func TestDeleteWithoutForceKeepsTheResourceGuard(t *testing.T) {
	t.Parallel()

	handler, _, _ := buildDeleteHandler(t, deleteFixtureOptions{
		sources:   nil,
		deleteErr: stack.ErrHasResources, audit: nil, logs: io.Discard,
		state: overrideState{deployment: overrideResourced},
		authz: selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitDeleteForced: true}},
	})

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, deleteRequest(t, "/api/stacks/acme/web/prod"))

	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Stack still contains resources.") {
		t.Fatalf("DELETE = %d %s, want 400 with the text of the guard", rec.Code, rec.Body.String())
	}
}

// errCheckpointRead is the failure of onceFailingState.
var errCheckpointRead = errors.New("checkpoint read failed")

// onceFailingState fails the first read of a checkpoint and answers a stack
// with no resources after it.
type onceFailingState struct {
	reads *atomic.Int32
}

func (s onceFailingState) Export(ctx context.Context, ref stack.Ref) (stack.Checkpoint, error) {
	if s.reads.Add(1) == 1 {
		return stack.Checkpoint{}, errCheckpointRead
	}

	return overrideState{deployment: overrideEmpty}.Export(ctx, ref)
}

// TestForcedDeleteFailsClosedWhenTheHandlerCannotCount is the handler layer
// alone: a count of the resources that fails refuses the forced delete, even
// when a later read, as the stack service makes it, finds no resources.
func TestForcedDeleteFailsClosedWhenTheHandlerCannotCount(t *testing.T) {
	t.Parallel()

	handler, stores, _ := buildDeleteHandler(t, deleteFixtureOptions{
		sources:   nil,
		deleteErr: nil, audit: nil, logs: io.Discard, state: onceFailingState{reads: &atomic.Int32{}},
		authz: selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitDeleteForced: true}},
	})

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, deleteRequest(t, "/api/stacks/acme/web/prod?force=true"))

	if rec.Code < http.StatusBadRequest || len(stores.forced)+len(stores.deleted) != 0 {
		t.Fatalf("DELETE = %d %s with %d forced deletes, want a refusal and none", rec.Code, rec.Body.String(),
			len(stores.forced))
	}
}
