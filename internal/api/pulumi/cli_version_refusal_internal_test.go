package pulumi

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// serverAudit keeps the installation entries that a refusal writes.
type serverAudit struct {
	mu      sync.Mutex
	entries []audit.Entry
}

func (a *serverAudit) Append(context.Context, namespace.Fence, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, audit.ErrInvalidEntry
}

func (a *serverAudit) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.entries = append(a.entries, e)

	return e, nil
}

func (a *serverAudit) List(context.Context, namespace.Name, audit.Page) (audit.Listing, error) {
	return audit.Listing{Entries: nil, More: false}, nil
}

func (a *serverAudit) Check(context.Context, namespace.Name) (audit.CheckResult, error) {
	return audit.CheckResult{Checked: 0, BadSequence: 0, Unchained: 0, Valid: true}, nil
}

// TestStartRefusalOfInvalidCLIVersionIsAudited sends the refusal of a start
// with an invalid CLI version straight to writeStateError, as if the handler
// had not checked the version. The answer must be a 400 with the code of an
// invalid update, and the refusal must write a denied audit entry.
func TestStartRefusalOfInvalidCLIVersionIsAudited(t *testing.T) {
	t.Parallel()

	store := &serverAudit{mu: sync.Mutex{}, entries: nil}
	logger := slog.New(slog.DiscardHandler)

	guard, err := refusal.New(nil, store, nil, logger, nil)
	if err != nil {
		t.Fatalf("refusal recorder: %v", err)
	}

	var h Handler

	h.logger = logger
	h.guard = guard

	refused := fmt.Errorf("start update u1 of acme/web/prod: %w", stack.ErrInvalidCLIVersion)
	p := identity.Principal{
		Subject: "alice", DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Kind: identity.KindPerson, Credential: "", JobID: "",
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/stacks/acme/web/prod/update/u1", nil)
	rec := httptest.NewRecorder()

	h.writeStateError(rec, req, p, identity.ServerObject(), refused)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d (%s)", rec.Code, http.StatusBadRequest, rec.Body.String())
	}

	var body struct {
		ErrorCode string `json:"errorCode"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body %q: %v", rec.Body.String(), err)
	}

	if body.ErrorCode != errcode.UpdateInvalid {
		t.Fatalf("error code = %q, want %q", body.ErrorCode, errcode.UpdateInvalid)
	}

	store.mu.Lock()
	defer store.mu.Unlock()

	for _, e := range store.entries {
		if e.Outcome == audit.OutcomeDenied && strings.Contains(e.Reason, "invalid CLI version") {
			return
		}
	}

	t.Fatalf("no denied audit entry with the reason %q: %+v", "invalid CLI version", store.entries)
}
