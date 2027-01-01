package signinsvc_test

import (
	"database/sql"
	"path/filepath"
	"strconv"
	"testing"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/internal/signinsvc"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

const (
	// accountSubject is the subject of the account of oidcAssertion.
	accountSubject = "corp:sub-1"
	// accountID is the principal of an account that a case makes before the
	// sign-in.
	accountID = "prn-account"
	// serviceName is a username that the glob of the cases matches.
	serviceName = "svc-deploy"
)

// storeWorld is the sign-in service over a real store, with a second
// connection for the rows that only another version or a restore makes.
type storeWorld struct {
	st   *sqlite.Store
	svc  *signinsvc.Service
	conn *sql.DB

	principals *principal.Service
	sessions   *session.Sessions
}

func newStoreWorld(t *testing.T) storeWorld {
	t.Helper()

	path := filepath.Join(t.TempDir(), "dustpan.db")

	st, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	conn, err := sql.Open("sqlite3", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatalf("open the database file: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close the database file: %v", closeErr)
		}
	})

	st.SetSignInFacts(signinpath.NewFacts([]string{"corp"}, nil))

	principals, err := principal.NewService(principal.Config{
		Store: st, Guard: principal.AdminOnlyGuard{}, Namespaces: nil, Tokens: nil, TempAdmins: st,
		GroupReach: nil, Now: testNow, NewID: nil,
	})
	if err != nil {
		t.Fatalf("principal service: %v", err)
	}

	sessions, err := session.NewSessions(
		session.SessionsConfig{Store: st, Providers: st, Inactivity: nil, Now: testNow},
	)
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}

	w := storeWorld{st: st, svc: nil, conn: conn, principals: principals, sessions: sessions}
	w.svc = w.serviceWith(t, st)

	return w
}

// run runs one statement on the second connection.
func (w storeWorld) run(t *testing.T, statement string) {
	t.Helper()

	if _, err := w.conn.ExecContext(t.Context(), statement); err != nil {
		t.Fatalf("run %q: %v", statement, err)
	}
}

// text returns the value that one query gives, or "" for no row.
func (w storeWorld) text(t *testing.T, query string) string {
	t.Helper()

	rows, err := w.conn.QueryContext(t.Context(), query)
	if err != nil {
		t.Fatalf("query %q: %v", query, err)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			t.Errorf("close the rows: %v", closeErr)
		}
	}()

	out := ""

	for rows.Next() {
		if err := rows.Scan(&out); err != nil {
			t.Fatalf("scan %q: %v", query, err)
		}
	}

	if err := rows.Err(); err != nil {
		t.Fatalf("read %q: %v", query, err)
	}

	return out
}

// addPerson stores the person of the account, as an administrator makes it, with
// the username when it is not empty.
func (w storeWorld) addPerson(t *testing.T, username string) {
	t.Helper()

	w.run(t, `INSERT INTO principals (id, subject, display_name, kind, source, created_at_ms, updated_at_ms)
		VALUES ('`+accountID+`', '`+accountSubject+`', 'Alice', 'person', 'oidc', 1, 1)`)

	if username != "" {
		w.run(t, `INSERT INTO external_principals
			(principal_id, username, classification_rule_id, classified_at_ms, classified_by, owner_id)
			VALUES ('`+accountID+`', '`+username+`', '', 0, '', '')`)
	}
}

// addSignedIn is addPerson for a person who signed in before.
func (w storeWorld) addSignedIn(t *testing.T, username string) {
	t.Helper()
	w.addPerson(t, username)
	w.run(t, `UPDATE principals SET last_sign_in_at_ms = 5 WHERE id = '`+accountID+`'`)
}

// addAdministrator gives the person of the account the role site-administrator.
func (w storeWorld) addAdministrator(t *testing.T) {
	t.Helper()

	e := changeEntry()
	e.Object = "grant:grt-a"

	g := access.Grant{
		ExpiresAt: nil, CreatedAt: testNow(), Condition: nil, Object: identity.ServerObject(), ID: "grt-a",
		Role: access.RoleSiteAdministrator, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: accountID},
	}
	if err := w.st.CreateGrant(t.Context(), g, namespace.Fence{Namespace: "", FailoverVersion: 0}, e, nil); err != nil {
		t.Fatalf("give the role: %v", err)
	}
}

// changeEntry returns the entry of a change that an administrator makes.
func changeEntry() audit.Entry {
	e := callerEntry()
	e.At, e.Namespace, e.Subject, e.Action = testNow(), audit.ServerScope, "admin", "server:manage-principals"
	e.Kind, e.Outcome = audit.KindChange, audit.OutcomeSuccess

	return e
}

// addRule stores a rule for svc-* and returns its ID.
func (w storeWorld) addRule(t *testing.T) string {
	t.Helper()

	glob, err := serviceclass.NewGlob("svc-*")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}

	rule, err := serviceclass.CreateRule(serviceclass.RuleWrite{
		At: testNow(), Glob: glob, OwnerID: "", Existing: serviceclass.ExistingSkip,
	}, "admin")
	if err != nil {
		t.Fatalf("rule: %v", err)
	}

	e := changeEntry()
	e.Object = serviceclass.RuleRef(rule.ID())

	if _, err := w.st.CreateClassificationRule(t.Context(), rule, e); err != nil {
		t.Fatalf("create the rule: %v", err)
	}

	return string(rule.ID())
}

// signIn signs the account in with the username of the identity provider.
func (w storeWorld) signIn(t *testing.T, username string) (signinsvc.Result, error) {
	t.Helper()

	a := oidcAssertion()
	a.UserName = username

	return w.svc.Complete(t.Context(), requestOf(oidcProvider(), a, nil))
}

// account is what the store holds for the account after a sign-in.
type account struct{ kind, username, rule string }

func (w storeWorld) account(t *testing.T) account {
	t.Helper()

	const values = ` FROM external_principals x JOIN principals p ON p.id = x.principal_id
		WHERE p.subject = '` + accountSubject + `'`

	return account{
		kind:     w.text(t, `SELECT kind FROM principals WHERE subject = '`+accountSubject+`'`),
		username: w.text(t, `SELECT x.username`+values),
		rule:     w.text(t, `SELECT x.classification_rule_id`+values),
	}
}

// liveSessions returns the number of sessions that did not end.
func (w storeWorld) liveSessions(t *testing.T) int {
	t.Helper()

	n, err := strconv.Atoi(w.text(t, `SELECT COUNT(*) FROM sessions WHERE ended_at_ms IS NULL`))
	if err != nil {
		t.Fatalf("count the sessions: %v", err)
	}

	return n
}

// entries returns the sign-in entries of the installation, the oldest first.
func (w storeWorld) entries(t *testing.T) []audit.Entry {
	t.Helper()

	l, err := w.st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit log: %v", err)
	}

	var out []audit.Entry

	for i := range l.Entries {
		if e := l.Entries[len(l.Entries)-1-i]; e.Action == session.ActionSignIn {
			out = append(out, e)
		}
	}

	return out
}
