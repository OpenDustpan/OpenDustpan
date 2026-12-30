package servertest_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/oauth/oauthtest"
	"opendustpan.org/opendustpan/internal/servertest"
	"opendustpan.org/opendustpan/pkg/backup"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/dustpan"
)

// corpSignInPath is the path of the start of a sign-in with the provider corp.
const corpSignInPath = "/api/server/sign-in/corp"

// TestSignInAfterARestoreOfAnOlderBackup restores a backup whose record of the
// sign-in provider is not the record of the running server. The server does
// not start again, so only the sign-in can write or compare the record.
func TestSignInAfterARestoreOfAnOlderBackup(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		// older changes the records to the state of the older backup.
		older string
		want  int
	}{
		{
			name: "the backup is from before the provider", older: "DELETE FROM oidc_providers",
			want: http.StatusSeeOther,
		},
		{
			name:  "the backup has another issuer for the provider",
			older: "UPDATE oidc_providers SET issuer = 'https://other-idp.example'",
			want:  http.StatusBadRequest,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			idp := corpProvider(t)
			c := restoredCluster(t, idp, tc.older)

			if got := corpSignIn(t, c, idp); got != tc.want {
				t.Fatalf("sign-in after the restore = %d, want %d", got, tc.want)
			}

			if tc.want != http.StatusSeeOther {
				return
			}

			// Restart fails the test when the server refuses the start.
			c.Stop(t, 0)
			c.Restart(t, 0)

			if got := corpSignIn(t, c, idp); got != tc.want {
				t.Fatalf("sign-in after the restart = %d, want %d", got, tc.want)
			}
		})
	}
}

// restoredCluster starts a server with the provider corp of idp, and restores a
// backup of the state that the statement older makes.
func restoredCluster(t *testing.T, idp *oauthtest.Provider, older string) *servertest.Cluster {
	t.Helper()

	target, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open backup target: %v", err)
	}

	c := servertest.Start(t, 1, dustpan.WithBackupTarget(target, "test"), dustpan.WithPublicURL(publicURL),
		dustpan.WithOIDCProvider(dustpan.OIDCProvider{
			HTTPClient: idp.Client(), ID: "corp", DisplayName: "Corp", Issuer: idp.Issuer(), ClientID: "dustpan",
			ClientSecret: "client-secret-for-tests", Scopes: nil, AutoCreate: true,
		}))

	changeRecords(t, c, older)

	id := startBackup(t, c, 0)
	if got := waitSessionBackup(t, c, id); got.State != string(backup.StateSucceeded) {
		t.Fatalf("backup ended %q (%s), want succeeded", got.State, got.Error)
	}

	if got := runRestore(t, c, id); got.State != string(backup.RestoreSucceeded) {
		t.Fatalf("restore ended %q (%s), want succeeded", got.State, got.Error)
	}

	return c
}

// changeRecords runs statement on the database of c.
func changeRecords(t *testing.T, c *servertest.Cluster, statement string) {
	t.Helper()

	conn, err := pgx.Connect(t.Context(), c.SchemaURL())
	if err != nil {
		t.Fatal("connect to the test database failed")
	}

	defer func() {
		if closeErr := conn.Close(t.Context()); closeErr != nil {
			t.Errorf("close the connection: %v", closeErr)
		}
	}()

	tag, err := conn.Exec(t.Context(), statement)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("change the record of the provider: %d rows, %v; want 1", tag.RowsAffected(), err)
	}
}

// corpProvider starts the identity provider of the provider corp.
func corpProvider(t *testing.T) *oauthtest.Provider {
	t.Helper()

	return oauthtest.New(t, oauthtest.Config{
		Now: time.Now, ClientID: "dustpan", ClientSecret: "client-secret-for-tests",
		RedirectURI: publicURL + corpSignInPath + "/callback", Algorithm: oauthtest.RS256,
		User: oauthtest.User{
			Subject: "248289761001", Name: "Alice Doe", PreferredUsername: "alice", Email: "alice@example.com",
		},
		Mode: oauthtest.ModeOIDC,
		Faults: oauthtest.Faults{
			WrongIssuer: false, WrongAudience: false, WrongNonce: false, Expired: false, BadSignature: false,
			AlgNone: false, UnknownKey: false, SkipPKCE: false, ExtraAudience: false, AuthorizedParty: "",
			IssuedIn: 0, IgnoreMaxAge: false, TokenType: "", UserinfoStatus: 0, UserinfoBody: "",
			UserinfoType: "", UserinfoRedirect: "", TokenRedirect: "", AuthTime: time.Time{},
			NoAuthTime: false, AuthMethods: nil, NoAuthMethods: false,
		},
		TLS: true,
	})
}

// corpSignIn signs in with idp on the instance 0 and returns the status of the
// callback.
func corpSignIn(t *testing.T, c *servertest.Cluster, idp *oauthtest.Provider) int {
	t.Helper()

	begin := browse(t, http.DefaultClient, c.URL(0)+corpSignInPath, nil)
	if begin.status != http.StatusFound {
		t.Fatalf("start of the sign-in = %d, want %d", begin.status, http.StatusFound)
	}

	answer := browse(t, idp.Client(), begin.location, nil)

	back, err := url.Parse(answer.location)
	if err != nil || !strings.HasPrefix(back.String(), publicURL+corpSignInPath) {
		t.Fatalf("redirect of the identity provider = %q, %v", answer.location, err)
	}

	return browse(t, http.DefaultClient, c.URL(0)+back.RequestURI(), begin.cookies).status
}

// page is the part of an answer that a browser uses in a sign-in.
type page struct {
	location string
	cookies  []*http.Cookie
	status   int
}

// browse sends a GET with cookies, as a browser that follows no redirect.
func browse(t *testing.T, client *http.Client, target string, cookies []*http.Cookie) page {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
	if err != nil {
		t.Fatalf("make the request: %v", err)
	}

	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}

	browser := *client
	browser.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	resp, err := browser.Do(req)
	if err != nil {
		t.Fatalf("send the request: %v", err)
	}

	if err := resp.Body.Close(); err != nil {
		t.Errorf("close the body: %v", err)
	}

	return page{location: resp.Header.Get("Location"), cookies: resp.Cookies(), status: resp.StatusCode}
}
