package dustpan_test

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
)

// plant runs statements on the database of r through a second connection, as a
// changed restore could write the rows.
func (r refusalRoutes) plant(t *testing.T, statements ...string) {
	t.Helper()

	conn, err := sql.Open("sqlite3", r.path)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close database: %v", closeErr)
		}
	}()

	for _, statement := range statements {
		if _, execErr := conn.ExecContext(t.Context(), statement); execErr != nil {
			t.Fatalf("plant: %v", execErr)
		}
	}
}

// TestTokenOfExternalServicePrincipalDoesNotAuthenticate plants the rows of a
// classification beside live tokens. Each route family answers as for an unknown
// token, and the audit log has a denied entry with the reason.
func TestTokenOfExternalServicePrincipalDoesNotAuthenticate(t *testing.T) {
	t.Parallel()

	const (
		person     = `(SELECT principal_id FROM access_tokens WHERE name = 'active')`
		robot      = `(SELECT principal_id FROM access_tokens WHERE name = 'idle')`
		makeKind   = `UPDATE principals SET kind = 'service' WHERE id = ` + person
		personKind = `UPDATE principals SET kind = 'person' WHERE id = ` + robot
		classify   = `INSERT INTO external_principals
			(principal_id, username, classification_rule_id, classified_at_ms, classified_by, owner_id)
			SELECT principal_id, 'svc', 'scr-one', 1, 'admin', '' FROM access_tokens WHERE name = `
	)

	planted := accesstoken.SecretPrefix + strings.Repeat("B", 43)
	digest := sha256.Sum256([]byte(planted))
	serviceToken := `INSERT INTO access_tokens (id, principal_id, name, kind, digest, created_at_ms, expires_at_ms)
		VALUES ('tok-planted', ` + robot + `, 'planted', 'service', '` + hex.EncodeToString(digest[:]) + `',
			(SELECT created_at_ms FROM access_tokens WHERE name = 'active'), 9000000000000)`

	for name, tc := range map[string]struct {
		reason     string
		statements []string
		service    bool
	}{
		"a live personal token": {service: false, statements: nil, reason: ""},
		"a service token of an external service principal": {
			service: true, statements: []string{serviceToken, classify + `'idle'`}, reason: "external service principal",
		},
		"a personal token of a classified person": {
			service: false, statements: []string{classify + `'active'`, makeKind}, reason: "external service principal",
		},
		"a service token of a person": {
			service: true, statements: []string{serviceToken, personKind}, reason: "owner does not fit the token",
		},
		"a personal token of a service principal": {
			service: false, statements: []string{makeKind}, reason: "owner does not fit the token",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRefusalRoutes(t)
			r.plant(t, tc.statements...)

			secret, id := r.secrets["active"], r.ids["active"]
			if tc.service {
				secret, id = planted, "tok-planted"
			}

			checkPlantedToken(t, r, secret, id, tc.reason)
		})
	}
}

// checkPlantedToken sends the token to each route family. An empty reason wants
// an answer that is not 401.
func checkPlantedToken(t *testing.T, r refusalRoutes, secret, id, reason string) {
	t.Helper()

	for i, route := range endedRoutes() {
		got := r.serve(t, route.path, route.scheme, secret, 20+i)

		if reason == "" {
			if got.Code == http.StatusUnauthorized {
				r.flush(t.Context())
				t.Errorf("%s: a live token = %d %s %+v", route.name, got.Code, got.Body, r.refusalEntries(t))
			}

			continue
		}

		requireSameAnswer(t, route.name, got, r.serve(t, route.path, route.scheme, r.secrets["unknown"], 40+i))
		r.flush(t.Context())

		found := false

		entries := r.refusalEntries(t)
		for j := range entries {
			e := &entries[j]
			found = found || e.Reason == reason && e.TokenID == id && e.Outcome == audit.OutcomeDenied
		}

		if !found {
			t.Errorf("%s: no denied entry of %s with the reason %q", route.name, id, reason)
		}
	}
}
