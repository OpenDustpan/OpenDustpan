package tfe_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// clientEncryptedWorkspaces serves the stub state version with the
// client-encryption bit that each version ID names. The service answers the
// bit: a known bit as stored, and an unknown bit as streamed, so a test can
// see that the handler asks the service and has no rule of its own.
type clientEncryptedWorkspaces struct {
	stubWorkspaces

	// bits maps a state version ID to its stored bit.
	bits map[workspace.StateVersionID]workspace.ClientEncrypted
	// streamed is the answer of the service for an unknown bit.
	streamed bool
	// fail is the error of the service, or nil.
	fail error
}

func (c clientEncryptedWorkspaces) ReadState(
	ctx context.Context, id workspace.StateVersionID,
) (workspace.StateVersion, error) {
	sv, ok := c.version(id)
	if !ok {
		return c.stubWorkspaces.ReadState(ctx, id)
	}

	return sv, nil
}

func (c clientEncryptedWorkspaces) StateVersionWorkspace(
	ctx context.Context, id workspace.StateVersionID,
) (workspace.ID, error) {
	return locateVia(ctx, c.ReadState, id)
}

func (c clientEncryptedWorkspaces) History(
	ctx context.Context, id workspace.ID, page workspace.Page,
) ([]workspace.StateVersion, int, error) {
	sv, ok := c.version("sv-history123")
	if !ok {
		return c.stubWorkspaces.History(ctx, id, page)
	}

	return []workspace.StateVersion{sv}, 1, nil
}

func (c clientEncryptedWorkspaces) ClientEncryptedOf(
	_ context.Context, sv workspace.StateVersion,
) (bool, error) {
	if c.fail != nil {
		return false, c.fail
	}

	if !sv.ClientEncrypted.Known() {
		return c.streamed, nil
	}

	return sv.ClientEncrypted.Encrypted(), nil
}

// version answers the stub state version with the stored bit of id.
func (c clientEncryptedWorkspaces) version(id workspace.StateVersionID) (workspace.StateVersion, bool) {
	bit, ok := c.bits[id]
	if !ok {
		var none workspace.StateVersion

		return none, false
	}

	sv := stubStateVersion()
	sv.ID = id
	sv.ClientEncrypted = bit

	return sv, true
}

// newClientEncryptedHandler returns a production Handler over workspaces.
func newClientEncryptedHandler(t *testing.T, workspaces clientEncryptedWorkspaces) *tfe.Handler {
	t.Helper()

	handler, err := tfe.NewHandler(tfe.Config{
		Registry:       nil,
		Authenticator:  tokenAuthenticator{},
		Authorizer:     allowAll(),
		AddressGate:    nil,
		Logger:         slog.New(slog.DiscardHandler),
		Namespaces:     newTestNamespaces(t),
		Workspaces:     workspaces,
		OutputChecker:  newTestOutputChecker(t, allowAll(), workspaces),
		BaseURL:        baseurl.Resolver{},
		Audit:          newTestAudit(),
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

// clientEncryptedAttribute decodes the client-encrypted attribute of one
// state version resource. A missing attribute decodes as absent.
type clientEncryptedAttribute struct {
	Attributes map[string]json.RawMessage `json:"attributes"`
}

// TestStateVersionClientEncrypted proves that each state version document
// shows the client-encryption bit as the boolean attribute client-encrypted.
// The value comes from the workspace service: a stored bit as stored, an
// unknown bit as the service streams it. An error of the service fails the
// read closed with 500 and shows no value.
func TestStateVersionClientEncrypted(t *testing.T) {
	t.Parallel()

	const listTarget = "/api/v2/state-versions?filter[organization][name]=acme&filter[workspace][name]=web"

	cases := []struct {
		name       string
		bits       map[workspace.StateVersionID]workspace.ClientEncrypted
		streamed   bool
		fail       error
		target     string
		decode     func(t *testing.T, body []byte) string
		wantStatus int
		want       string
	}{
		{
			name: "read of an encrypted version",
			bits: map[workspace.StateVersionID]workspace.ClientEncrypted{
				"sv-enc123": workspace.ClientEncryptedYes,
			},
			target:     "/api/v2/state-versions/sv-enc123",
			wantStatus: http.StatusOK,
			want:       "true",
			streamed:   false,
			fail:       nil,
			decode:     decodeReadClientEncrypted,
		},
		{
			name: "read of a plain version",
			bits: map[workspace.StateVersionID]workspace.ClientEncrypted{
				"sv-plain123": workspace.ClientEncryptedNo,
			},
			target:     "/api/v2/state-versions/sv-plain123",
			wantStatus: http.StatusOK,
			want:       "false",
			streamed:   false,
			fail:       nil,
			decode:     decodeReadClientEncrypted,
		},
		{
			name: "read of a version stored before the bit asks the service",
			bits: map[workspace.StateVersionID]workspace.ClientEncrypted{
				"sv-old123": workspace.ClientEncryptedUnknown,
			},
			streamed:   true,
			target:     "/api/v2/state-versions/sv-old123",
			wantStatus: http.StatusOK,
			want:       "true",
			fail:       nil,
			decode:     decodeReadClientEncrypted,
		},
		{
			name: "list of an encrypted version",
			bits: map[workspace.StateVersionID]workspace.ClientEncrypted{
				"sv-history123": workspace.ClientEncryptedYes,
			},
			target:     listTarget,
			wantStatus: http.StatusOK,
			want:       "true",
			streamed:   false,
			fail:       nil,
			decode:     decodeListedClientEncrypted,
		},
		{
			name: "list of a plain version",
			bits: map[workspace.StateVersionID]workspace.ClientEncrypted{
				"sv-history123": workspace.ClientEncryptedNo,
			},
			target:     listTarget,
			wantStatus: http.StatusOK,
			want:       "false",
			streamed:   false,
			fail:       nil,
			decode:     decodeListedClientEncrypted,
		},
		{
			name: "an error of the service fails the read closed",
			bits: map[workspace.StateVersionID]workspace.ClientEncrypted{
				"sv-enc123": workspace.ClientEncryptedYes,
			},
			fail:       errTestInternal,
			target:     "/api/v2/state-versions/sv-enc123",
			wantStatus: http.StatusInternalServerError,
			want:       "",
			streamed:   false,
			decode:     decodeReadClientEncrypted,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			handler := newClientEncryptedHandler(t, clientEncryptedWorkspaces{
				stubWorkspaces: stubWorkspaces{}, bits: tc.bits, streamed: tc.streamed, fail: tc.fail,
			})

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, stateRequest(t, tc.target))

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tc.wantStatus, rec.Body.String())
			}

			if tc.want == "" {
				return
			}

			got := tc.decode(t, rec.Body.Bytes())
			if got != tc.want {
				t.Fatalf("client-encrypted = %s, want %s; body %s", got, tc.want, rec.Body.String())
			}
		})
	}
}

// decodeReadClientEncrypted returns the raw client-encrypted attribute of the
// state version in a read document.
func decodeReadClientEncrypted(t *testing.T, body []byte) string {
	t.Helper()

	var doc struct {
		Data clientEncryptedAttribute `json:"data"`
	}

	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("decode read: %v", err)
	}

	return doc.Data.raw()
}

// decodeListedClientEncrypted returns the raw client-encrypted attribute of
// the one state version in a list document.
func decodeListedClientEncrypted(t *testing.T, body []byte) string {
	t.Helper()

	var doc struct {
		Data []clientEncryptedAttribute `json:"data"`
	}

	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("decode list: %v", err)
	}

	if len(doc.Data) != 1 {
		t.Fatalf("list holds %d versions, want 1", len(doc.Data))
	}

	return doc.Data[0].raw()
}

// raw returns the raw client-encrypted attribute, or "absent" when the
// resource has none.
func (a clientEncryptedAttribute) raw() string {
	raw, ok := a.Attributes["client-encrypted"]
	if !ok {
		return "absent"
	}

	return string(raw)
}
