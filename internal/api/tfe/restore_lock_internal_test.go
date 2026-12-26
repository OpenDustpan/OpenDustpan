package tfe

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// TestNobodyHoldsTheLockOfARestore calls each check of the handler alone, with
// a caller that has the reserved subject and is the job that the lock names. No
// check takes it as the holder, and the check of the binding refuses it, also
// for a lock that names no job.
func TestNobodyHoldsTheLockOfARestore(t *testing.T) {
	t.Parallel()

	for _, jobID := range []string{"job-a", ""} {
		var (
			ws workspace.Workspace
			p  identity.Principal
		)

		// A restore stores no job in its lock. The planted job shows that the
		// check of the holder does not rely on it.
		ws.Lock = workspace.NewRestoreLock(time.UnixMilli(1), "rst-1", jobID)
		ws.Lock.JobID = jobID
		p.Subject, p.JobID, p.Credential = workspace.RestoreLockHolder, jobID, identity.CredentialJobToken

		if holdsLock(ws, p) {
			t.Errorf("job %q: the caller holds the lock of a restore, want that nobody holds it", jobID)
		}

		if !lockTakenByOtherToken(ws, p) {
			t.Errorf("job %q: the check of the binding passes, want a refusal", jobID)
		}
	}
}

// deniedStore is an audit store that keeps the entries. knownNamespace gives each
// namespace.
type (
	deniedStore struct {
		audit.Store

		entries []audit.Entry
	}
	knownNamespace struct{}
)

func (s *deniedStore) Append(_ context.Context, _ namespace.Fence, e audit.Entry) (audit.Entry, error) {
	s.entries = append(s.entries, e)

	return e, nil
}

func (knownNamespace) Get(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	var ns namespace.Namespace

	ns.Name = name

	return ns, nil
}

// TestJobDoesNotWriteUnderTheLockOfARestore sends the write of the job that the lock
// names, with the subject of the lock, straight to the refusal of the handler, as if
// each other layer failed. The answer is 409, with one denied entry.
//
// Guard under test: SetByRestore in lockTakenByOtherToken.
func TestJobDoesNotWriteUnderTheLockOfARestore(t *testing.T) {
	t.Parallel()

	store := &deniedStore{Store: nil, entries: nil}

	rec, err := refusal.New(identity.AdminOnly{}, store, knownNamespace{}, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}

	obj, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}

	var (
		h  Handler
		ws workspace.Workspace
		p  identity.Principal
	)

	h.guard, h.logger = rec, slog.New(slog.DiscardHandler)
	ws.Lock = workspace.NewRestoreLock(time.UnixMilli(1), "rst-1", "job-a")
	ws.Lock.JobID = "job-a"
	p.Subject, p.JobID, p.Credential = ws.Lock.Holder, "job-a", identity.CredentialJobToken

	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", http.NoBody)

	if !h.refuseLockOfOtherToken(w, r, p, obj, ws) || w.Code != http.StatusConflict {
		t.Errorf("answer = %d %s, want 409", w.Code, w.Body)
	}

	// The job may not see the name of a person, but a restore is no person.
	if body := w.Body.String(); !strings.Contains(body, "then use force-unlock") {
		t.Errorf("answer = %s, want the restore and what ends the lock", body)
	}

	if len(store.entries) != 1 || store.entries[0].Action != string(identity.ActionUnitWrite) {
		t.Errorf("entries = %+v, want one denied write", store.entries)
	}
}
