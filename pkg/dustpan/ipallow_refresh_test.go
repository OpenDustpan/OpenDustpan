package dustpan_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/session"
)

// refreshPath is a path under the sign-in prefix of the console. The handler
// that renews the session is another change, so the router answers a status
// other than 403 for it: the test looks at the list check only.
const refreshPath = "/api/dustpan/v1/session/refresh"

// refreshInstallationList is the installation list of the refresh test.
const refreshInstallationList = "203.0.113.0/24"

// TestRefreshDeniedOutsideList proves that the list check runs on the refresh
// path: a request with only the refresh cookie from an address outside the
// installation list gets 403 with access.ip-not-allowed and sets no cookie, and
// the same request from an address inside the list passes the list check. It
// passes on main, because allowlistRequest already matches the refresh cookie,
// and it fails when session.RefreshCookie leaves that case.
func TestRefreshDeniedOutsideList(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		remote string
		denied bool
	}{
		{name: "from an address outside the list", remote: "192.0.2.9:4000", denied: true},
		{name: "from an address inside the list", remote: "203.0.113.7:4000", denied: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv, st := newIPAllowlistServerWith(t, true)
			dustpan.SeedInstallationList(t, st, refreshInstallationList)

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, refreshPath, http.NoBody)
			req.RemoteAddr = tc.remote
			req.AddCookie(&http.Cookie{
				Name: session.RefreshCookie, Value: "refresh-token-of-the-test",
				Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
			})

			rec := httptest.NewRecorder()
			startedHandler(t, srv).ServeHTTP(rec, req)

			body := rec.Body.String()
			refused := rec.Code == http.StatusForbidden && strings.Contains(body, `"errorCode":"access.ip-not-allowed"`)

			if refused != tc.denied {
				t.Fatalf("refresh from %s = %d %s, refused by the list = %t, want %t",
					tc.remote, rec.Code, body, refused, tc.denied)
			}

			if tc.denied && len(rec.Result().Cookies()) != 0 {
				t.Fatalf("refresh from %s set cookies %v, want none", tc.remote, rec.Result().Cookies())
			}
		})
	}
}
