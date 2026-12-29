package tfe_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// newDenialHandler returns a production Handler whose Upload returns refusal
// and whose audit store is store.
func newDenialHandler(t *testing.T, refusal error, store audit.Store) *tfe.Handler {
	t.Helper()

	return newRefusingHandler(t, workspace.ErrNotLocked, refusal, store, slog.DiscardHandler)
}

// newLoggedRefusingHandler is newDenialHandler with its log in out.
func newLoggedRefusingHandler(t *testing.T, refusal error, store audit.Store, out io.Writer) *tfe.Handler {
	t.Helper()

	return newRefusingHandler(t, workspace.ErrNotLocked, refusal, store, slog.NewTextHandler(out, nil))
}

// newDeclareHandler returns a handler whose workspace service refuses each
// declare with refusal.
func newDeclareHandler(t *testing.T, refusal error, store audit.Store) *tfe.Handler {
	t.Helper()

	return newRefusingHandler(t, refusal, workspace.ErrUploadDenied, store, slog.DiscardHandler)
}

// newRefusingHandler returns a handler whose workspace service refuses each
// declare with declare and each upload with upload.
func newRefusingHandler(
	t *testing.T, declare, upload error, store audit.Store, log slog.Handler,
) *tfe.Handler {
	t.Helper()

	service := writeWorkspaces{
		stubWorkspaces: stubWorkspaces{},
		begin: func(
			_ context.Context, _ workspace.ID, _ string, _ workspace.NewState,
		) (workspace.PendingState, error) {
			return workspace.PendingState{}, declare
		},
		upload: func(
			_ context.Context, _ workspace.StateVersionID, _ token.Token, _ io.Reader,
		) (workspace.StateVersion, error) {
			return workspace.StateVersion{}, upload
		},
		discard: func(_ context.Context, _ workspace.StateVersionID, _ token.Token, _ io.Reader) error {
			return nil
		},
	}

	handler, err := tfe.NewHandler(tfe.Config{
		Registry:       nil,
		Authenticator:  tokenAuthenticator{},
		Authorizer:     allowAll(),
		AddressGate:    nil,
		Logger:         slog.New(log),
		Namespaces:     newTestNamespaces(t),
		Workspaces:     service,
		OutputChecker:  newTestOutputChecker(t, allowAll(), service),
		BaseURL:        baseurl.Resolver{},
		Audit:          store,
		Gate:           nil,
		MaxStateBytes:  0,
		OnAuditFailure: nil,
		DenialLimiter:  nil,
		Sessions:       nil,
		SessionPolicy:  nil,
		StateGuard:     stategate.Off("the test keeps no gates"),
		Placer:         testPlacer(),
		Pools:          nil,
	})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	return handler
}

// putDeniedUpload sends a state upload of the finalized stub version with a
// fresh capability and returns the answer.
func putDeniedUpload(t *testing.T, handler *tfe.Handler) *httptest.ResponseRecorder {
	t.Helper()

	capability, err := token.New()
	if err != nil {
		t.Fatalf("token: %v", err)
	}

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, uploadRequest(t, "/api/v2/state-uploads/sv-test123/"+capability.Reveal(), "state"))

	return rec
}

// TestUploadStateAuditsDenial proves that a state upload that the service
// refuses with ErrUploadDenied writes one denied entry for unit:write: who
// (the holder of the version), what (the unit and the version) and why (the
// text of the refusal). The cases are the refusals of a retry: a version with
// no upload receipt and a retry whose MD5 is not the MD5 of the receipt.
func TestUploadStateAuditsDenial(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		reason string
	}{
		{name: "zero receipt", reason: "state version sv-test123 has no upload receipt"},
		{name: "MD5 mismatch", reason: "state version sv-test123 is finalized with other content"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := &memAuditStore{entries: nil, err: nil, mu: sync.Mutex{}}
			refusal := fmt.Errorf("%w: %s", workspace.ErrUploadDenied, tc.reason)

			rec := putDeniedUpload(t, newDenialHandler(t, refusal, store))

			checkJSONAPIError(t, rec, http.StatusForbidden)

			listing, err := store.List(t.Context(), "acme", audit.Page{Size: 0, Before: 0})
			if err != nil {
				t.Fatalf("list: %v", err)
			}

			if len(listing.Entries) != 1 {
				t.Fatalf("entries = %d, want 1 denial entry", len(listing.Entries))
			}

			got := listing.Entries[0]

			switch {
			case got.Outcome != audit.OutcomeDenied:
				t.Fatalf("outcome = %q, want %q", got.Outcome, audit.OutcomeDenied)
			case got.Action != string(identity.ActionUnitWrite):
				t.Fatalf("action = %q, want %q", got.Action, identity.ActionUnitWrite)
			case got.Subject != "tester":
				t.Fatalf("subject = %q, want the holder of the version", got.Subject)
			case got.Namespace != "acme" || got.Version != "sv-test123":
				t.Fatalf("entry names %s version %q, want acme version sv-test123", got.Namespace, got.Version)
			case !strings.Contains(got.Reason, tc.reason):
				t.Fatalf("reason = %q, want it to hold %q", got.Reason, tc.reason)
			default:
			}
		})
	}
}

// TestUploadStateDenialAuditFailsClosed proves that a refused upload whose
// denial entry is lost answers 500 and never the refusal alone.
func TestUploadStateDenialAuditFailsClosed(t *testing.T) {
	t.Parallel()

	store := &memAuditStore{entries: nil, err: errAuditBoom, mu: sync.Mutex{}}
	refusal := fmt.Errorf("%w: state version sv-test123 has no upload receipt", workspace.ErrUploadDenied)

	rec := putDeniedUpload(t, newDenialHandler(t, refusal, store))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("refused upload with a lost entry answers %d, want %d", rec.Code, http.StatusInternalServerError)
	}
}

// TestUploadStateUnderManualLockIsAudited proves that an upload that a manual
// lock stopped answers 409 and writes one denied entry. The entry has a fixed
// reason and not the text of the person who made the lock.
func TestUploadStateUnderManualLockIsAudited(t *testing.T) {
	t.Parallel()

	store := &memAuditStore{entries: nil, err: nil, mu: sync.Mutex{}}
	refusal := fmt.Errorf("%w: %w: text of the holder", workspace.ErrLocked, manuallock.ErrLocked)

	rec := putDeniedUpload(t, newDenialHandler(t, refusal, store))
	checkJSONAPIError(t, rec, http.StatusConflict)

	if body := rec.Body.String(); strings.Contains(body, "text of the holder") ||
		!strings.Contains(body, "state-version.upload-locked") {
		t.Fatalf("body = %s, want the fixed text and the code state-version.upload-locked", body)
	}

	store.mu.Lock()
	defer store.mu.Unlock()

	if len(store.entries) != 1 || store.entries[0].Outcome != audit.OutcomeDenied ||
		store.entries[0].Action != string(identity.ActionUnitWriteUnlocked) ||
		!strings.Contains(store.entries[0].Reason, "manual lock") ||
		strings.Contains(store.entries[0].Reason, "text of the holder") {
		t.Fatalf("entries = %+v, want one denied entry with the fixed reason", store.entries)
	}
}

// TestDeclareUnderManualLockIsAudited proves that a declare that a manual lock
// stopped answers 409 and writes one denied entry with the unlocked-write
// action.
func TestDeclareUnderManualLockIsAudited(t *testing.T) {
	t.Parallel()

	store := &memAuditStore{entries: nil, err: nil, mu: sync.Mutex{}}
	refusal := fmt.Errorf("%w: %w", workspace.ErrLocked, manuallock.ErrLocked)

	const body = `{"data":{"type":"state-versions","attributes":{"serial":4,` +
		`"lineage":"seed-lineage","md5":"d41d8cd98f00b204e9800998ecf8427e"}}}`

	rec := httptest.NewRecorder()
	newDeclareHandler(t, refusal, store).ServeHTTP(
		rec, createStateRequest(t, "/api/v2/workspaces/ws-test123/state-versions", body),
	)

	if rec.Code != http.StatusConflict {
		t.Fatalf("declare under a manual lock answers %d, want 409: %s", rec.Code, rec.Body)
	}

	store.mu.Lock()
	defer store.mu.Unlock()

	if len(store.entries) != 1 || store.entries[0].Outcome != audit.OutcomeDenied ||
		store.entries[0].Action != string(identity.ActionUnitWriteUnlocked) {
		t.Fatalf("entries = %+v, want one denied entry with the unlocked-write action", store.entries)
	}
}

// TestUploadUnderManualLockHidesTheLock sends an upload that a manual lock on
// the collection of the workspace stopped. The upload URL is the only credential
// of the request, so the answer holds nothing about the lock: no holder, no
// object, no reason and no time. The declare of a signed-in writer still names
// the holder and the reason.
func TestUploadUnderManualLockHidesTheLock(t *testing.T) {
	t.Parallel()

	coll := collection.Ref{Namespace: "acme", Name: "payments"}
	manual := &manuallock.LockedError{
		Lock: manuallock.Lock{
			Since: time.Date(2026, 10, 23, 9, 30, 0, 0, time.UTC), Holder: "user-1", Reason: "release freeze",
			Target: manuallock.CollectionTarget(coll),
		},
		Unit: collection.UnitRef{Namespace: "acme", Tool: "opentofu", Name: "web"}, Noun: "workspace", Name: "acme/web",
	}
	refusal := fmt.Errorf("%w: %w", workspace.ErrLocked, manual)

	rec := putDeniedUpload(t, newDenialHandler(t, refusal, newTestAudit()))
	checkJSONAPIError(t, rec, http.StatusConflict)

	for _, hidden := range []string{"user-1", "release freeze", "payments", "acme", "2026-10-23"} {
		if strings.Contains(rec.Body.String(), hidden) {
			t.Errorf("answer %s holds %q", rec.Body, hidden)
		}
	}

	const body = `{"data":{"type":"state-versions","attributes":{"serial":4,` +
		`"lineage":"seed-lineage","md5":"d41d8cd98f00b204e9800998ecf8427e"}}}`

	declare := httptest.NewRecorder()
	newDeclareHandler(t, refusal, newTestAudit()).ServeHTTP(
		declare, createStateRequest(t, "/api/v2/workspaces/ws-test123/state-versions", body),
	)

	if got := declare.Body.String(); !strings.Contains(got, "user-1") || !strings.Contains(got, "release freeze") {
		t.Errorf("declare answers %s, want the holder and the reason", got)
	}
}

// TestUploadUnderClaimOfAnotherJobHidesTheClaim sends an upload that the claim of
// another job stopped. The upload URL is the only credential of the request, so the
// answer holds nothing about the claim. The log line names the claim, its job and
// its case for the operator.
func TestUploadUnderClaimOfAnotherJobHidesTheClaim(t *testing.T) {
	t.Parallel()

	for _, held := range []*workspace.WholeUnitHeldError{
		{Claim: "clm-hidden", Job: "job-hidden", Case: workspace.StrictDataSource},
		{Claim: "clm-hidden", Job: "job-hidden", Case: workspace.StrictNone},
	} {
		t.Run("case "+string(held.Case), func(t *testing.T) {
			t.Parallel()

			var log bytes.Buffer

			handler := newLoggedRefusingHandler(t, fmt.Errorf("finalize state: %w", held), newTestAudit(), &log)
			rec := putDeniedUpload(t, handler)
			checkJSONAPIError(t, rec, http.StatusLocked)

			wantHidden(t, rec.Body.String(), "hidden", "data-source")

			for _, want := range []string{"claim=clm-hidden", "job=job-hidden", "case=" + string(held.Case)} {
				if !strings.Contains(log.String(), want) {
					t.Errorf("log %s holds no %s", log.String(), want)
				}
			}
		})
	}
}
