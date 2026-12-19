package server_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

// listManagerDenied denies namespace:manage-ip-allowlist on the namespace
// acme and allows every other call. A check on another object, for example
// the installation, passes: so a test that expects the refusal fails when the
// handler checks the wrong object.
type listManagerDenied struct{}

func (listManagerDenied) Authorize(
	_ context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if action == identity.ActionNamespaceManageIPAllowlist && obj == identity.NamespaceObject("acme") {
		return fmt.Errorf("%w: %s may not %s on %q", identity.ErrDenied, p.Subject, action, obj.String())
	}

	return nil
}

func (listManagerDenied) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	var none identity.Scope

	return none, nil
}

// namespaceListEnv is a settings env with the test declarations and the
// declaration of the list of a namespace.
func namespaceListEnv(t *testing.T, authz identity.Authorizer) keyedSettingsEnv {
	t.Helper()

	reg, err := setting.NewRegistry(append(settingtest.Declarations(), ipallow.NamespaceSettingDeclarations()...))
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	return newKeyedSettingsEnvAs(t, reg, authz)
}

// readNamespaceSettings reads the settings of acme with the test token.
func readNamespaceSettings(t *testing.T, e keyedSettingsEnv) response {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, settingsNSURL, nil)
	req.Header.Set("Authorization", "Bearer test-token")

	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)

	return response{status: rec.Code, header: rec.Header(), body: rec.Body.String()}
}

// namespaceEntries counts the audit entries of acme with the outcome.
func namespaceEntries(t *testing.T, e keyedSettingsEnv, outcome audit.Outcome) int {
	t.Helper()

	n := 0

	entries := listNamespaceEntries(t, e.st, "acme")
	for i := range entries {
		if entries[i].Outcome == outcome {
			n++
		}
	}

	return n
}

// TestNamespaceListNeedsTheListAction is the hostile table of the HTTP layer
// for the extra action of the list of a namespace: a holder of
// namespace:manage-settings without namespace:manage-ip-allowlist on the
// namespace cannot set or delete the list. The refusal stores nothing, keeps
// the revision and writes one denied entry. Another key of the namespace
// needs no extra action.
func TestNamespaceListNeedsTheListAction(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
		want int
	}{
		{name: "set the list", body: `{"ipAllowlist.namespace":"10.0.0.0/8"}`, want: http.StatusForbidden},
		{name: "delete the list", body: `{"ipAllowlist.namespace":null}`, want: http.StatusForbidden},
		{
			name: "set the list and another key", body: `{"ipAllowlist.namespace":"10.0.0.0/8","test.nsLimit":6}`,
			want: http.StatusForbidden,
		},
		{name: "another key", body: `{"test.nsLimit":6}`, want: http.StatusOK},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := namespaceListEnv(t, listManagerDenied{})
			etag := readNamespaceSettings(t, e).header.Get("ETag")

			r := e.patch(t, tokenPatch(settingsNSURL, etag, "key-"+tc.name, tc.body))
			wantSettingsStatus(t, r, tc.want)

			if tc.want == http.StatusOK {
				return
			}

			if got := readNamespaceSettings(t, e).header.Get("ETag"); got != etag {
				t.Fatalf("a refused change moved the settings: ETag %q, want %q", got, etag)
			}

			if n := namespaceEntries(t, e, audit.OutcomeSuccess); n != 0 {
				t.Fatalf("a refused change wrote %d change entries", n)
			}

			if n := namespaceEntries(t, e, audit.OutcomeDenied); n != 1 {
				t.Fatalf("denied entries = %d, want 1", n)
			}
		})
	}
}

// TestNamespaceListValues proves the answers of the namespace settings route
// for the list: a valid list is stored and shown with its source, and a bad
// list answers 400 with ip-allowlist.invalid-cidr and stores nothing.
func TestNamespaceListValues(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		value string
		want  int
	}{
		{name: "a valid list", value: `"10.0.0.0/8,2001:db8::/32"`, want: http.StatusOK},
		{name: "an entry that is not an address", value: `"not-a-cidr"`, want: http.StatusBadRequest},
		{name: "an empty list", value: `""`, want: http.StatusBadRequest},
		{name: "65 entries", value: `"` + manyAddresses(ipallow.MaxEntries+1) + `"`, want: http.StatusBadRequest},
		{
			name: "a value over 4096 bytes", value: `"` + strings.Repeat("::,", 1365) + `::"`,
			want: http.StatusBadRequest,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := namespaceListEnv(t, allowAll{})
			etag := readNamespaceSettings(t, e).header.Get("ETag")

			r := e.patch(t, tokenPatch(settingsNSURL, etag, "key-"+tc.name, `{"ipAllowlist.namespace":`+tc.value+`}`))
			wantSettingsStatus(t, r, tc.want)

			if tc.want == http.StatusOK {
				read := readNamespaceSettings(t, e).body
				if !strings.Contains(read, `"value":"10.0.0.0/8,2001:db8::/32"`) ||
					!strings.Contains(read, `"source":"database"`) {
					t.Fatalf("read = %s, want the list from the database", read)
				}

				return
			}

			if !strings.Contains(r.body, `"errorCode":"ip-allowlist.invalid-cidr"`) {
				t.Fatalf("body = %s, want the code ip-allowlist.invalid-cidr", r.body)
			}

			if got := readNamespaceSettings(t, e).header.Get("ETag"); got != etag {
				t.Fatalf("a refused change moved the settings: ETag %q, want %q", got, etag)
			}
		})
	}
}

// manyAddresses returns a list of n distinct IPv4 addresses.
func manyAddresses(n int) string {
	items := make([]string, 0, n)
	for i := range n {
		items = append(items, fmt.Sprintf("10.0.%d.%d", i/256, i%256))
	}

	return strings.Join(items, ",")
}

// TestNamespaceListReadNeedsTheListAction is the hostile table of the read
// of the list: the settings of a namespace leave out the list for a caller
// without namespace:manage-ip-allowlist on the namespace, in the answer of a
// GET and in the answer of a PATCH of another key. A holder of the action
// reads it.
func TestNamespaceListReadNeedsTheListAction(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		authz identity.Authorizer
		want  bool
	}{
		{name: "a caller without the list action", authz: listManagerDenied{}, want: false},
		{name: "a caller with the list action", authz: allowAll{}, want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := namespaceListEnv(t, tc.authz)
			read := readNamespaceSettings(t, e)
			if got := strings.Contains(read.body, `"key":"ipAllowlist.namespace"`); got != tc.want {
				t.Fatalf("GET shows the list: %t, want %t: %s", got, tc.want, read.body)
			}

			r := e.patch(t, tokenPatch(settingsNSURL, read.header.Get("ETag"), "key-read", `{"test.nsLimit":6}`))
			wantSettingsStatus(t, r, http.StatusOK)

			if got := strings.Contains(r.body, `"key":"ipAllowlist.namespace"`); got != tc.want {
				t.Fatalf("PATCH answer shows the list: %t, want %t: %s", got, tc.want, r.body)
			}
		})
	}
}
