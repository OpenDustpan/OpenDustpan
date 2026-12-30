package dustpan_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// Give every test principal administrative access. A grant alone must
// never make a service, job or agent eligible to remove a lock under a hold.
type heldAuth struct{}

func (heldAuth) AuthenticateToken(_ context.Context, token string) (identity.Principal, error) {
	var p identity.Principal
	p.Admin, p.Subject, p.TokenID = true, "user:al", "tok-1"
	p.Kind, p.Credential = identity.KindPerson, identity.CredentialAccessToken
	switch token {
	case adminToken:
	case "service":
		p.Kind, p.Subject = identity.KindService, "service:ci"
	case "agent":
		p.Kind = identity.KindAgent
	case "job":
		p.JobID, p.Credential = "job-other", identity.CredentialJobToken
	case "trust":
		p.Credential = identity.CredentialTrustToken
	default:
		return identity.Principal{}, identity.ErrUnauthenticated
	}
	return p, nil
}

type heldTFE struct {
	store   *dustpan.BuiltinStore
	server  *dustpan.Server
	handler http.Handler
	open    func(*testing.T, string)
}

func TestHeldForceUnlockViaTFE(t *testing.T) {
	t.Parallel()
	t.Run("sqlite", checkSQLiteHeldTFE)
	t.Run("postgres", checkPostgresHeldTFE)
}

func checkSQLiteHeldTFE(t *testing.T) {
	t.Parallel()
	path := sqlitetest.Path(t)
	s := newHeldTFE(t, "sqlite:"+path)
	db, err := sql.Open("sqlite3", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	s.open = func(t *testing.T, id string) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), storetest.OpenHoldStatement(id)); err != nil {
			t.Fatal(err)
		}
	}
	s.check(t)
}

func checkPostgresHeldTFE(t *testing.T) {
	t.Parallel()
	base := os.Getenv(postgresURLEnv)
	if base == "" {
		t.Skipf("set %s to run PostgreSQL", postgresURLEnv)
	}
	url := isolatedPostgresURL(t, base)
	s := newHeldTFE(t, url)
	db, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal("connect to test schema")
	}
	t.Cleanup(func() {
		if closeErr := db.Close(context.WithoutCancel(t.Context())); closeErr != nil {
			t.Error(closeErr)
		}
	})
	s.open = func(t *testing.T, id string) {
		t.Helper()
		if _, err := db.Exec(t.Context(), storetest.OpenHoldStatement(id)); err != nil {
			t.Fatal(err)
		}
	}
	s.check(t)
}

func newHeldTFE(t *testing.T, database string) *heldTFE {
	t.Helper()
	st, err := dustpan.OpenStore(t.Context(), database, dustpan.WithStoreInsecureTransport())
	if err != nil {
		t.Fatal("open test store")
	}
	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for kind, subject := range map[principal.Kind]string{principal.KindPerson: "user:al", principal.KindService: "service:ci"} {
		id := "prn-" + string(kind)
		err = st.CreatePrincipal(t.Context(), principal.Principal{
			CreatedAt: now, UpdatedAt: now, DisabledAt: time.Time{}, ID: id, Subject: subject, DisplayName: subject,
			Kind: kind, Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: false,
		}, storetest.ServerChange(now, principal.Ref(id)))
		if err != nil {
			t.Fatal(err)
		}
	}
	srv, err := dustpan.NewServer(append(builtinServerOptions(t), dustpan.WithBuiltinStore(st),
		dustpan.WithSettings(st.SettingStore(), access.SettingDeclarations(), nil),
		dustpan.WithAuthenticator(heldAuth{}))...)
	if err != nil {
		t.Fatal(err)
	}
	s := &heldTFE{store: st, server: srv, handler: startedHandler(t, srv), open: nil}
	rec := s.post(t, "/api/server/namespaces", adminToken, `{"name":"acme"}`, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("namespace: %d %s", rec.Code, rec.Body)
	}
	return s
}

func (s *heldTFE) post(t *testing.T, path, token, body, channel string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	if channel != "" {
		r.Header.Set("Dustpan-Channel", channel)
	}
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, r)
	return rec
}

const unlockWithReason = `{"data":{"attributes":{"reason":"checked resources"}}}`

func (s *heldTFE) check(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		name, token, body, channel string
		want                       int
	}{
		{"no-reason", adminToken, "", "", 409},
		{"same-job", adminToken, unlockWithReason, "", 409},
		{"service", "service", unlockWithReason, "", 409},
		{"agent", "agent", unlockWithReason, "", 403},
		{"job", "job", unlockWithReason, "", 403},
		{"trust", "trust", unlockWithReason, "", 409},
		{"agent-channel", adminToken, unlockWithReason, "agent", 409},
		{"mcp", adminToken, unlockWithReason, "mcp", 409},
		{"proxy", adminToken, unlockWithReason, "console, MCP-Proxy", 409},
		{"person", adminToken, unlockWithReason, "", 200},
		{"console", adminToken, unlockWithReason, "console", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := s.lock(t, tc.name)
			path := "/api/v2/workspaces/" + before.ID.String() + "/actions/force-unlock"
			rec := s.post(t, path, tc.token, tc.body, tc.channel)
			if rec.Code != tc.want {
				t.Fatalf("got %d, want %d: %s", rec.Code, tc.want, rec.Body)
			}
			s.checkLock(t, &before, tc.want, tc.channel)
		})
	}
}

func (s *heldTFE) lock(t *testing.T, name string) workspace.Workspace {
	t.Helper()
	ws, err := s.server.Workspaces().
		Create(t.Context(), workspace.Ref{Namespace: "acme", Name: workspace.Name(name)}, placeWorkspace(t, s.store, "acme"))
	if err != nil {
		t.Fatal(err)
	}
	locked, err := s.server.Workspaces().Lock(t.Context(), ws.ID, "runner", "apply")
	if err != nil {
		t.Fatal(err)
	}
	if name == "same-job" {
		locked.Lock.JobID = "job-lost"
		locked.Revision++
		if err = s.store.SaveWorkspace(t.Context(), locked, fenceOf(t, s.store, "acme")); err != nil {
			t.Fatal(err)
		}
	}
	s.open(t, ws.ID.String())
	persisted, err := s.server.Workspaces().GetByID(t.Context(), locked.ID)
	if err != nil {
		t.Fatal(err)
	}
	return persisted
}

func (s *heldTFE) checkLock(t *testing.T, before *workspace.Workspace, status int, channel string) {
	t.Helper()
	ctx := t.Context()
	after, err := s.server.Workspaces().GetByID(ctx, before.ID)
	if err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK && (after.Lock != before.Lock || after.Revision != before.Revision) {
		t.Fatal("refusal changed the lock")
	}
	want := 0
	if status == http.StatusOK {
		want = 1
		if after.Lock.Locked() || after.LastRelease.By != "user:al" ||
			after.LastRelease.Kind != workspace.ReleaseForced {
			t.Fatal("expected a forced release by the authenticated person")
		}
		_, lockErr := s.server.Workspaces().Lock(ctx, before.ID, "next", "apply")
		if !errors.Is(lockErr, changehold.ErrHeld) {
			t.Fatalf("hold lost: %v", lockErr)
		}
	}
	s.checkAudit(t, before.ID, want, channel)
}

func (s *heldTFE) checkAudit(t *testing.T, id workspace.ID, want int, channel string) {
	t.Helper()
	list, err := s.store.ListObject(t.Context(), "acme", id.String(), audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for i := range list.Entries {
		e := &list.Entries[i]
		if e.ObjectID != id.String() || e.Action != string(identity.ActionUnitWriteForced) ||
			e.Outcome != audit.OutcomeSuccess {
			continue
		}
		count++
		checkHeldActor(t, e, channel)
	}
	if count != want {
		t.Fatalf("successful audit records: %d", count)
	}
}

func checkHeldActor(t *testing.T, e *audit.Entry, channel string) {
	t.Helper()
	if e.Subject != "user:al" || e.PrincipalKind != "person" || e.TokenID != "tok-1" || e.JobID != "" ||
		e.Channel != audit.NormalizeChannel(channel) || e.Reason != "checked resources" {
		t.Fatal("force-unlock audit does not match the authenticated caller")
	}
}
