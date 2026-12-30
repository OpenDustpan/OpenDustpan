package dustpan

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/internal/clientip"
	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/internal/placementtest"
	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/accesstoken/accesstokentest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type holdHTTPAuth struct{}

func (holdHTTPAuth) AuthenticateToken(_ context.Context, token string) (identity.Principal, error) {
	var p identity.Principal
	if token != itemKeyCleanupTestToken {
		return p, identity.ErrUnauthenticated
	}
	p.Admin, p.Subject = true, "user:al"
	p.Credential, p.Kind = identity.CredentialAccessToken, identity.KindPerson
	return p, nil
}

const seedHTTPHold = `INSERT INTO change_holds
 (unit_id,cause,job_id,phase,namespace_id,tool,operation_id,claim_token,started_at_ms,opened_at_ms,open_code)
 SELECT i.unit_id,'end-not-confirmed','job-lost',0,n.id,i.tool,'op-lost',1,1,2,'lease-ended'
 FROM inventory i JOIN namespaces n ON n.name = i.namespace WHERE n.name='acme' AND i.tool='opentofu'`

func TestHoldReleaseHTTP(t *testing.T) {
	t.Parallel()
	t.Run("sqlite", checkSQLiteHoldHTTP)
	t.Run("postgres", checkPostgresHoldHTTP)
}

func checkSQLiteHoldHTTP(t *testing.T) {
	t.Parallel()
	path := sqlitetest.Path(t)
	db, err := sql.Open("sqlite3", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	exerciseHoldHTTP(
		t,
		"sqlite:"+path,
		func() {
			if _, e := db.ExecContext(t.Context(), seedHTTPHold); e != nil {
				t.Fatal(e)
			}
		},
	)
}

func checkPostgresHoldHTTP(t *testing.T) {
	t.Parallel()
	base := os.Getenv("DUSTPAN_TEST_POSTGRES_URL")
	if base == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to test PostgreSQL")
	}
	url := freshPostgresSchemaURL(t, base)
	db, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal("connect to isolated schema")
	}
	t.Cleanup(func() {
		if closeErr := db.Close(context.WithoutCancel(t.Context())); closeErr != nil {
			t.Error(closeErr)
		}
	})
	exerciseHoldHTTP(t, url, func() {
		if _, e := db.Exec(t.Context(), seedHTTPHold); e != nil {
			t.Fatal(e)
		}
	})
}

func holdPersonalKey(letter string) string {
	return accesstoken.SecretPrefix + strings.Repeat(letter, 43)
}

func seedHoldPersonalToken(t *testing.T, st *BuiltinStore, at time.Time, owner, letter string) {
	t.Helper()
	var token accesstoken.Token
	token.ID, token.PrincipalID, token.Kind = "tok-"+letter, owner, accesstoken.KindPersonal
	token.CreatedAt, token.ExpiresAt, token.Name, token.CreatedBy = at, at.Add(24*time.Hour), "test", "fixture"
	entry := storetest.ServerChange(at, accesstoken.TokenRef(owner, token.ID))
	err := st.CreateToken(
		t.Context(),
		token,
		sha256.Sum256([]byte(holdPersonalKey(letter))),
		entry,
		accesstokentest.AllowFixture,
	)
	if err != nil {
		t.Fatal(err)
	}
}

func holdHTTPServer(t *testing.T, st *BuiltinStore) (*Server, *settings) {
	t.Helper()
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for id, subject := range map[string]string{"prn-person": "user:al", "prn-other": "user:bob"} {
		err := st.CreatePrincipal(t.Context(), principal.Principal{
			CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: id, Subject: subject, DisplayName: subject,
			Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: false,
		}, storetest.ServerChange(at, principal.Ref(id)))
		if err != nil {
			t.Fatal(err)
		}
	}
	seedHoldPersonalToken(t, st, at, "prn-person", "a")
	seedHoldPersonalToken(t, st, at, "prn-other", "b")
	cfg := holdSettings(t, st)
	WithClock(func() time.Time { return at.Add(time.Hour) })(cfg)
	cfg.authorizer = nil
	cfg.authenticator = holdHTTPAuth{}
	cfg.observed = metrics.NewServerMetrics(cfg.version, cfg.now())
	WithSettings(st.SettingStore(), access.SettingDeclarations(), nil)(cfg)
	srv, err := buildServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	return srv, cfg
}

func exerciseHoldHTTP(t *testing.T, database string, seed func()) {
	t.Helper()
	st, err := OpenStore(t.Context(), database, WithStoreInsecureTransport())
	if err != nil {
		t.Fatal("open test store")
	}
	srv, cfg := holdHTTPServer(t, st)
	// Use the server's post-wrapping authentication, authorization and gates.
	// The private routes are not part of the server's ordinary handler.
	svc, err := newServices(cfg, srv.tokens, cfg.authorizer)
	if err != nil {
		t.Fatal(err)
	}
	if err = svc.addCollectionServices(cfg, cfg.accessLimits); err != nil {
		t.Fatal(err)
	}
	api, err := newHoldReleaseAPI(&svc, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	ns := createNamespaceOverHTTP(t, srv, st, "acme")
	ws, err := srv.workspaces.Create(
		t.Context(),
		workspace.Ref{Namespace: "acme", Name: "web"},
		placementtest.Workspace(t, st, ns.Fence()),
	)
	if err != nil {
		t.Fatal(err)
	}
	before := seedHoldHTTPState(t, srv.workspaces, ws.ID)
	seed()
	path := "/api/dustpan/v1/namespaces/acme/units/" + ws.ID.String() + "/change-hold"
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
	req.Header.Set("Authorization", "Bearer "+itemKeyCleanupTestToken)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("default route returned %d", rec.Code)
	}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := clientip.WithAddr(r.Context(), netip.MustParseAddr("127.0.0.1"))
		api.ServeHTTP(w, r.WithContext(ctx))
	}))
	defer listener.Close()
	checkHoldHTTP(t, listener.URL+path)
	after, err := st.CurrentStateVersion(t.Context(), ws.ID)
	if err != nil || !after.Sealed || after.Lineage == before.Lineage || after.ID == before.ID ||
		after.FenceBy != "user:al" {
		t.Fatalf("release did not publish a sealed fence by the person: %v", err)
	}
	checkHoldHTTPAudit(t, st, ws.ID)
	checkIncompleteHoldHTTP(t, &svc, cfg)
}

func seedHoldHTTPState(t *testing.T, svc *workspace.Service, id workspace.ID) workspace.StateVersion {
	t.Helper()
	locked, err := svc.Lock(t.Context(), id, "alice", "apply")
	if err != nil {
		t.Fatal(err)
	}
	in := workspace.StreamInput{Holder: "alice", LockID: locked.Lock.ID, MD5: "", ExpectCurrent: nil}
	var auth workspace.StreamAuthority
	body := strings.NewReader(`{"version":4,"lineage":"l1","serial":1,"marker":"original"}`)
	v, err := svc.WriteState(t.Context(), id, in, auth, body)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.Unlock(t.Context(), id, "alice"); err != nil {
		t.Fatal(err)
	}
	return v
}

const holdReleaseJSON = `{"jobs":["job-lost"],"reason":"operator checked resources"}`

func checkHoldHTTP(t *testing.T, url string) {
	t.Helper()
	if data := holdCall(t, url, holdPersonalKey("b"), "", 404); strings.Contains(data, "job-lost") {
		t.Fatal("disclosed jobs")
	}
	data := holdCall(t, url, holdPersonalKey("a"), "", 200)
	if !strings.Contains(data, `"job-lost"`) || strings.Contains(data, "op-lost") {
		t.Fatalf("wrong preview: %s", data)
	}
	path := url + "/release"
	stale := strings.Replace(holdReleaseJSON, "job-lost", "job-other", 1)
	if data = holdCall(t, path, holdPersonalKey("a"), stale, 409); !strings.Contains(data, "change-hold.changed") {
		t.Fatal("expected changed set")
	}
	holdCall(t, path, holdPersonalKey("a"), holdReleaseJSON, 204)
	if data = holdCall(t, url, holdPersonalKey("a"), "", 200); !strings.Contains(data, `"changeHolds":[]`) {
		t.Fatal("still held")
	}
	data = holdCall(t, path, holdPersonalKey("a"), holdReleaseJSON, 409)
	if !strings.Contains(data, "change-hold.none") {
		t.Fatal("expected no remaining hold")
	}
}

func holdCall(t *testing.T, url, token, body string, want int) string {
	t.Helper()
	method := http.MethodGet
	if body != "" {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil || strings.Contains(string(b), token) {
		t.Fatal("read error or exposed token")
	}
	if resp.StatusCode != want {
		t.Fatalf("%s got %d, want %d: %s", method, resp.StatusCode, want, b)
	}
	return string(b)
}

func checkHoldHTTPAudit(t *testing.T, st *BuiltinStore, id workspace.ID) {
	t.Helper()
	entries, err := st.ListObject(t.Context(), "acme", id.String(), audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for i := range entries.Entries {
		e := &entries.Entries[i]
		if e.Action != string(identity.ActionUnitWriteForced) || e.Outcome != audit.OutcomeSuccess {
			continue
		}
		count++
		if e.Subject != "user:al" || e.TokenID != "tok-a" || e.Reason != "operator checked resources" ||
			e.Channel != audit.ChannelAPI {
			t.Fatal("wrong audit identity or reason")
		}
	}
	if count != 1 {
		t.Fatalf("release audit entries %d", count)
	}
}

func checkIncompleteHoldHTTP(t *testing.T, svc *services, cfg *settings) {
	t.Helper()
	for _, damage := range []func(*services){
		func(s *services) { s.holdRelease = nil },
		func(s *services) { s.stateWrite.guard = nil },
		func(s *services) { s.namespaces = nil },
	} {
		bad := *svc
		damage(&bad)
		api, err := newHoldReleaseAPI(&bad, cfg, nil)
		if api != nil || !errors.Is(err, changeholdsvc.ErrMissingDependency) {
			t.Fatal("incomplete hold API")
		}
	}
}
