package tfe_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// newDenialHandler returns a production Handler whose Upload returns refusal
// and whose audit store is store.
func newDenialHandler(t *testing.T, refusal error, store audit.Store) *tfe.Handler {
	t.Helper()

	return newRefusingHandler(t, refusals{begin: workspace.ErrNotLocked, upload: refusal}, store)
}

// refusals holds the errors that a stub service answers with.
type refusals struct {
	begin  error
	upload error
}

// newRefusingHandler returns a handler whose service refuses each create and
// each upload with the errors of refuse, with the audit store given.
func newRefusingHandler(t *testing.T, refuse refusals, store audit.Store) *tfe.Handler {
	t.Helper()

	service := writeWorkspaces{
		stubWorkspaces: stubWorkspaces{},
		begin: func(
			_ context.Context, _ workspace.ID, _ string, _ workspace.NewState,
		) (workspace.PendingState, error) {
			return workspace.PendingState{}, refuse.begin
		},
		upload: func(
			_ context.Context, _ workspace.StateVersionID, _ token.Token, _ io.Reader,
		) (workspace.StateVersion, error) {
			return workspace.StateVersion{}, refuse.upload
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
		Logger:         slog.New(slog.DiscardHandler),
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
