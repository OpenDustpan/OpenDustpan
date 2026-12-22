package server_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
)

// listViewURL is the view of the IP allowlist of the namespace acme.
const listViewURL = settingsNSURL + "/ip-allowlist"

// readListView reads the view with the test token.
func readListView(t *testing.T, e keyedSettingsEnv) response {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, listViewURL, nil)
	req.Header.Set("Authorization", "Bearer test-token")

	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)

	return response{status: rec.Code, header: rec.Header(), body: rec.Body.String()}
}

// TestListViewValues is the hostile table of the view for the value of the
// list: each bad value answers 400 and changes nothing, a key outside the
// group answers 400 settings.key-unknown, and a valid list is stored.
func TestListViewValues(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
		want int
		code string
	}{
		{name: "a valid list", body: `{"ipAllowlist.namespace":"10.0.0.0/8"}`, want: http.StatusOK, code: ""},
		{
			name: "an entry that is not an address", body: `{"ipAllowlist.namespace":"not-a-cidr"}`,
			want: http.StatusBadRequest, code: "ip-allowlist.invalid-cidr",
		},
		{
			name: "an empty list", body: `{"ipAllowlist.namespace":""}`,
			want: http.StatusBadRequest, code: "ip-allowlist.invalid-cidr",
		},
		{
			name: "65 entries", body: `{"ipAllowlist.namespace":"` + manyAddresses(ipallow.MaxEntries+1) + `"}`,
			want: http.StatusBadRequest, code: "ip-allowlist.invalid-cidr",
		},
		{
			name: "a value over 4096 bytes", body: `{"ipAllowlist.namespace":"` + strings.Repeat("::,", 1365) + `::"}`,
			want: http.StatusBadRequest, code: "ip-allowlist.invalid-cidr",
		},
		{
			name: "a key outside the view", body: `{"test.nsLimit":6}`,
			want: http.StatusBadRequest, code: "settings.key-unknown",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := namespaceListEnv(t, allowAll{})
			etag := readListView(t, e).header.Get("ETag")

			r := e.patch(t, tokenPatch(listViewURL, etag, "key-"+tc.name, tc.body))
			wantSettingsStatus(t, r, tc.want)

			if tc.want == http.StatusOK {
				if !strings.Contains(r.body, `"value":"10.0.0.0/8"`) || strings.Contains(r.body, "test.nsLimit") {
					t.Fatalf("answer = %s, want the list and no setting outside the view", r.body)
				}

				return
			}

			if !strings.Contains(r.body, `"errorCode":"`+tc.code+`"`) {
				t.Fatalf("body = %s, want the code %s", r.body, tc.code)
			}

			if got := readListView(t, e).header.Get("ETag"); got != etag {
				t.Fatalf("a refused change moved the settings: ETag %q, want %q", got, etag)
			}
		})
	}
}

// TestListViewFreshStep proves that the view keeps the fresh-step rule of the
// settings resource: the test registry has no freshAuthEnabled, so the step
// is on (fail closed). An access token narrows the list, and gets 403
// mfa.fresh-step-required for a widen, which changes nothing.
func TestListViewFreshStep(t *testing.T) {
	t.Parallel()

	e := namespaceListEnv(t, allowAll{})

	first := e.patch(t, tokenPatch(listViewURL, readListView(t, e).header.Get("ETag"), "key-first",
		`{"ipAllowlist.namespace":"10.0.0.0/8"}`))
	wantSettingsStatus(t, first, http.StatusOK)

	narrow := e.patch(t, tokenPatch(listViewURL, first.header.Get("ETag"), "key-narrow",
		`{"ipAllowlist.namespace":"10.1.0.0/16"}`))
	wantSettingsStatus(t, narrow, http.StatusOK)

	widen := e.patch(t, tokenPatch(listViewURL, narrow.header.Get("ETag"), "key-widen",
		`{"ipAllowlist.namespace":"10.0.0.0/8"}`))
	wantSettingsStatus(t, widen, http.StatusForbidden)

	if !strings.Contains(widen.body, settingsFreshCode) {
		t.Fatalf("body = %s, want the code mfa.fresh-step-required", widen.body)
	}

	if got := readListView(t, e); got.header.Get("ETag") != narrow.header.Get("ETag") ||
		!strings.Contains(got.body, `"value":"10.1.0.0/16"`) {
		t.Fatalf("a refused widen changed the list: %s", got.body)
	}
}

// TestListViewNeedsTheListAction proves that a read and a change of the view
// need namespace:manage-ip-allowlist on the namespace, besides the settings
// action: a caller without it gets 403, and the change stores nothing.
func TestListViewNeedsTheListAction(t *testing.T) {
	t.Parallel()

	e := namespaceListEnv(t, listManagerDenied{})

	if r := readListView(t, e); r.status != http.StatusForbidden {
		t.Fatalf("GET = %d %s, want 403", r.status, r.body)
	}

	etag := readNamespaceSettings(t, e).header.Get("ETag")

	r := e.patch(t, tokenPatch(listViewURL, etag, "key-denied", `{"ipAllowlist.namespace":"10.0.0.0/8"}`))
	wantSettingsStatus(t, r, http.StatusForbidden)

	if got := readNamespaceSettings(t, e).header.Get("ETag"); got != etag {
		t.Fatalf("a refused change moved the settings: ETag %q, want %q", got, etag)
	}
}

// TestListViewIsTheResource proves that the view adds no rule: a change
// through the view and a change through the settings of the namespace give
// one revision line, the same ETag and the same audit action.
func TestListViewIsTheResource(t *testing.T) {
	t.Parallel()

	e := namespaceListEnv(t, allowAll{})

	viaView := e.patch(t, tokenPatch(listViewURL, readListView(t, e).header.Get("ETag"), "key-view",
		`{"ipAllowlist.namespace":"10.0.0.0/8"}`))
	wantSettingsStatus(t, viaView, http.StatusOK)

	if got := readNamespaceSettings(t, e).header.Get("ETag"); got != viaView.header.Get("ETag") {
		t.Fatalf("settings ETag = %q, want the ETag of the view %q", got, viaView.header.Get("ETag"))
	}

	viaSettings := e.patch(t, tokenPatch(settingsNSURL, viaView.header.Get("ETag"), "key-settings",
		`{"ipAllowlist.namespace":"10.1.0.0/16"}`))
	wantSettingsStatus(t, viaSettings, http.StatusOK)

	if got := readListView(t, e).header.Get("ETag"); got != viaSettings.header.Get("ETag") {
		t.Fatalf("view ETag = %q, want the ETag of the settings %q", got, viaSettings.header.Get("ETag"))
	}

	changes := 0

	entries := listNamespaceEntries(t, e.st, "acme")
	for i := range entries {
		if entries[i].Action == string(identity.ActionNamespaceManageSettings) &&
			entries[i].Outcome == audit.OutcomeSuccess {
			changes++
		}
	}

	if changes != 2 {
		t.Fatalf("change entries = %d, want 2 with the action namespace:manage-settings", changes)
	}
}
