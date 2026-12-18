package trustrules_test

import (
	"database/sql"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// protectedGroup stores the group "operators" with installation-operator on
// the installation and returns its ID.
func (e *env) protectedGroup() string {
	e.t.Helper()

	at := time.UnixMilli(1_700_000_000_000).UTC()
	g := principal.Group{
		CreatedAt: at, UpdatedAt: at, ID: "grp-operators", Name: "operators", Description: "",
		Source: principal.SourceLocal, MemberCount: 0, ClosedToIdentityProvider: false,
	}

	if err := e.store.CreateGroup(e.t.Context(), g, storetest.ServerChange(at, "group:"+g.ID)); err != nil {
		e.t.Fatalf("create group: %v", err)
	}

	e.grant(access.Subject{Kind: access.SubjectGroup, ID: g.ID}, access.RoleInstallationOperator,
		identity.ServerObject())

	return g.ID
}

// plantMember stores a membership of the principal id in the group with a
// second connection. No API adds a principal of a namespace to a group; a
// restored backup or a row of another version can still hold one.
func (e *env) plantMember(groupID, id string) {
	e.t.Helper()

	conn, err := sql.Open("sqlite3", e.path)
	if err != nil {
		e.t.Fatalf("open database: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			e.t.Errorf("close database: %v", closeErr)
		}
	}()

	const plant = `INSERT INTO group_members (group_id, principal_id, added_at_ms) VALUES (?, ?, ?)`
	if _, execErr := conn.ExecContext(e.t.Context(), plant, groupID, id, int64(1_700_000_000_000)); execErr != nil {
		e.t.Fatalf("plant a member: %v", execErr)
	}
}

// TestCreateRefusesAHolderOnAProtectedMember proves that a holder of
// principal:manage-tokens on the principal alone cannot make a trust rule
// for a principal in a protected group. A rule gives the tokens of its
// principal, as the token route does. The answer names the group and the
// missing action, the refusal is audited, and no rule is stored.
func TestCreateRefusesAHolderOnAProtectedMember(t *testing.T) {
	t.Parallel()

	e := newEnv(t, allActions())

	direct := e.principalWithSubject("direct", "", principal.KindPerson)
	e.grant(access.Subject{Kind: access.SubjectPrincipal, ID: direct}, access.RoleTokenManager,
		identity.PrincipalObject(e.worker))

	groupID := e.protectedGroup()
	e.plantMember(groupID, e.worker)

	status, body := e.do(http.MethodPost, rulesURL, directToken, ruleBody("deploy", e.worker))
	if status != http.StatusForbidden || errorCode(t, body) != errcode.TokenReachExceeded {
		t.Fatalf("create for a protected member = %d %s, want 403 %s", status, body, errcode.TokenReachExceeded)
	}

	message := errorMessage(t, body)
	if !strings.Contains(message, groupID) || !strings.Contains(message, "server:backup") {
		t.Fatalf("message = %q, want the group %q and server:backup", message, groupID)
	}

	failures := createFailureEntries(t, e)
	if len(failures) != 1 || failures[0].Subject != "direct" || !strings.Contains(failures[0].Reason, "server:backup") {
		t.Fatalf("failure entries = %+v, want one of direct that names server:backup", failures)
	}

	if got := e.mustList(); len(got) != 0 {
		t.Fatalf("rules = %+v, want none", got)
	}
}
