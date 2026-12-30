package dustpan

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/placementtest"
	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func TestTFEForceUnlockHold(t *testing.T) {
	t.Parallel()
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		path := sqlitetest.Path(t)
		exerciseTFEHold(t, "sqlite:"+path, func() { seedCLIHold(t, path) })
	})
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		base := os.Getenv("DUSTPAN_TEST_POSTGRES_URL")
		if base == "" {
			t.Skip("set DUSTPAN_TEST_POSTGRES_URL to test PostgreSQL")
		}
		url := freshPostgresSchemaURL(t, base)
		exerciseTFEHold(t, url, func() {
			db, err := pgx.Connect(t.Context(), url)
			if err != nil {
				t.Fatal("connect to isolated schema")
			}
			defer func() {
				if e := db.Close(context.WithoutCancel(t.Context())); e != nil {
					t.Error(e)
				}
			}()
			if _, err = db.Exec(t.Context(), seedHTTPHold); err != nil {
				t.Fatal(err)
			}
		})
	})
}

func exerciseTFEHold(t *testing.T, database string, seed func()) {
	t.Helper()
	st, err := OpenStore(t.Context(), database, WithStoreInsecureTransport())
	if err != nil {
		t.Fatal("open test store")
	}
	srv, _ := holdHTTPServer(t, st)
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

	client := holdHTTPClient{handler: srv.Handler()}
	path := "/api/v2/workspaces/" + ws.ID.String() + "/actions/force-unlock"
	const body = `{"data":{"attributes":` + holdReleaseJSON + `}}`
	person := holdPersonalKey("a")
	checkTFEHoldRefusals(t, client, path, body)
	current, err := st.CurrentStateVersion(t.Context(), ws.ID)
	if err != nil || current.ID != before.ID {
		t.Fatalf("refusal changed state: %v", err)
	}

	data := client.call(t, path, person, body, http.StatusOK)
	if !strings.Contains(data, ws.ID.String()) {
		t.Fatal("missing workspace in release response")
	}
	after, err := st.CurrentStateVersion(t.Context(), ws.ID)
	if err != nil || !after.Sealed || after.Lineage == before.Lineage || after.ID == before.ID ||
		after.FenceBy != "user:al" {
		t.Fatalf("missing release fence: %v", err)
	}
	preview := "/api/dustpan/v1/namespaces/acme/units/" + ws.ID.String() + "/change-hold"
	if data = client.call(t, preview, person, "", http.StatusOK); !strings.Contains(data, `"changeHolds":[]`) {
		t.Fatal("still held")
	}
	checkHoldHTTPAudit(t, st, ws.ID)
}

func checkTFEHoldRefusals(t *testing.T, client holdHTTPClient, path, body string) {
	t.Helper()
	person := holdPersonalKey("a")
	data := client.call(t, path, holdPersonalKey("b"), body, http.StatusNotFound)
	if strings.Contains(data, "job-lost") {
		t.Fatal("disclosed jobs")
	}
	client.call(t, path, person, strings.Replace(body, `["job-lost"]`, `[]`, 1), http.StatusUnprocessableEntity)
	client.call(t, path, person, strings.Replace(body, "job-lost", "job-stale", 1), http.StatusConflict)
}
