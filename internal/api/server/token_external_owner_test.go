package server_test

import (
	"database/sql"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// execOnDatabase runs one statement on the database of f through a second
// connection.
func (f accessFixture) execOnDatabase(t *testing.T, statement string) {
	t.Helper()

	conn, err := sql.Open("sqlite3", f.path)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close database: %v", closeErr)
		}
	}()

	if _, execErr := conn.ExecContext(t.Context(), statement); execErr != nil {
		t.Fatalf("seed: %v", execErr)
	}
}

// newestEntry returns the newest entry of the installation.
func (f accessFixture) newestEntry(t *testing.T) audit.Entry {
	t.Helper()

	l, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: 1, Before: 0})
	if err != nil || len(l.Entries) != 1 {
		t.Fatalf("list the audit log = %d entries, %v", len(l.Entries), err)
	}

	return l.Entries[0]
}

// TestServiceTokenOfExternalOwner makes and rotates a service token of an
// external service principal on each route that can. Each one answers 409, no
// token exists, and the audit log has a denied entry with the code.
func TestServiceTokenOfExternalOwner(t *testing.T) {
	t.Parallel()

	const owner = "prn-svc-plain"

	for name, tc := range map[string]struct {
		path, body, object string
		planted            int
	}{
		"make": {
			path: "/api/server/service-tokens", body: `{"name":"ci","principalId":"` + owner + `"}`,
			object: principal.Ref(owner), planted: 0,
		},
		"make for a principal": {
			path: "/api/server/principals/" + owner + "/tokens", body: `{"name":"ci"}`,
			object: principal.Ref(owner), planted: 0,
		},
		"rotate": {
			path: "/api/server/service-tokens/tok-old/rotate", body: `{}`,
			object: accesstoken.TokenRef(owner, "tok-old"), planted: 1,
		},
		"rotate for a principal": {
			path: "/api/server/principals/" + owner + "/tokens/tok-old/rotate", body: `{}`,
			object: accesstoken.TokenRef(owner, "tok-old"), planted: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newAccessFixture(t)
			f.seedService(t, "svc-plain")
			f.execOnDatabase(t, `INSERT INTO external_principals
				(principal_id, username, classification_rule_id, classified_at_ms, classified_by, owner_id)
				VALUES ('`+owner+`', 'svc-plain', 'scr-one', 1, 'admin', '')`)

			if tc.planted == 1 {
				f.execOnDatabase(t, `INSERT INTO access_tokens
					(id, principal_id, name, kind, digest, created_at_ms, expires_at_ms, created_by)
					VALUES ('tok-old', '`+owner+`', 'old', 'service', 'd-old', 1, 9000000000000, 'admin')`)
			}

			checkExternalRefusal(t, f, tc.path, tc.body, tc.object)

			if n := f.countStoredTokens(t); n != tc.planted {
				t.Errorf("stored tokens = %d, want %d", n, tc.planted)
			}
		})
	}
}

// checkExternalRefusal sends body to path and checks the answer 409 with the
// code, and the denied entry of object.
func checkExternalRefusal(t *testing.T, f accessFixture, path, body, object string) {
	t.Helper()

	rec := f.postWithSessionOf(t, "ann", path, body)
	if rec.Code != http.StatusConflict {
		t.Fatalf("answer = %d %s, want %d", rec.Code, rec.Body.String(), http.StatusConflict)
	}

	var doc struct {
		ErrorCode string `json:"errorCode"`
		Message   string `json:"message"`
	}

	decodeInto(t, rec.Body.String(), &doc)

	if doc.ErrorCode != errcode.PrincipalExternalAccount || doc.Message != accesstoken.ErrExternalOwner.Error() {
		t.Errorf("answer = %+v, want the code %s and its text", doc, errcode.PrincipalExternalAccount)
	}

	e := f.newestEntry(t)
	if e.Outcome != audit.OutcomeDenied || e.Reason != errcode.PrincipalExternalAccount {
		t.Errorf("entry = %+v, want a denied entry with the code", e)
	}

	if e.Object != object || e.Subject != "ann" {
		t.Errorf("entry of %s by %s, want %s by ann", e.Object, e.Subject, object)
	}
}
