package postgres

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// queuedWrite is one form of a write that takes a namespace. run calls held while the
// transaction holds its locks.
type queuedWrite struct {
	run  func(ctx context.Context, s *Store, f namespace.Fence, held func() error) error
	name string
}

// exclusiveWrites are the forms that take a namespace alone.
func exclusiveWrites() []queuedWrite {
	lock := func(take func(ctx context.Context, open auditlock.Open, f namespace.Fence) error) func(
		ctx context.Context, s *Store, f namespace.Fence, held func() error,
	) error {
		return func(ctx context.Context, s *Store, f namespace.Fence, held func() error) error {
			return openTx(ctx, s.inTx, func(open auditlock.Open) error {
				if err := take(ctx, open, f); err != nil {
					return err
				}

				return held()
			})
		}
	}

	return []queuedWrite{
		{name: "Fence", run: lock(func(ctx context.Context, open auditlock.Open, f namespace.Fence) error {
			_, err := auditlock.Fence(ctx, open, f)

			return err
		})},
		{name: "Existing", run: lock(func(ctx context.Context, open auditlock.Open, f namespace.Fence) error {
			_, err := auditlock.Existing(ctx, open, f.Namespace)

			return err
		})},
		{name: "Namespace", run: lock(func(ctx context.Context, open auditlock.Open, f namespace.Fence) error {
			_, err := auditlock.Namespace(ctx, open, f.Namespace)

			return err
		})},
	}
}

// sharedWrites are the forms that take a namespace next to other writes.
func sharedWrites() []queuedWrite {
	return []queuedWrite{
		{name: "a fenced write", run: func(
			ctx context.Context, s *Store, f namespace.Fence, held func() error,
		) error {
			return s.inFencedTx(ctx, f, func(*db.Queries) error { return held() })
		}},
		{name: "a write that appends", run: func(
			ctx context.Context, s *Store, f namespace.Fence, held func() error,
		) error {
			return s.inSharedAppendTx(ctx, f, func(auditlock.Tx) error { return held() })
		}},
		{name: "a fence check after a read", run: func(
			ctx context.Context, s *Store, f namespace.Fence, held func() error,
		) error {
			return openTx(ctx, s.inMinimumTx, func(open auditlock.Open) error {
				if err := checkFenceForShare(ctx, open, f); err != nil {
					return err
				}

				return held()
			})
		}},
		{name: "a notification write with no entry", run: func(
			ctx context.Context, s *Store, f namespace.Fence, held func() error,
		) error {
			row, err := s.queries.GetNamespace(ctx, f.Namespace.String())
			if err != nil {
				return err
			}

			w := scopedWrite{
				scope: known(notify.StoredScope(row.ID, f.Namespace.String())), mismatch: notify.ErrInvalid,
				label: "", entry: nil,
			}

			return s.inScopedTx(ctx, f, w, func(*db.Queries, notify.Scope) error { return held() })
		}},
	}
}

// TestExclusiveWriteGetsItsTurn holds a namespace with a shared write, lets an exclusive
// write wait, and then starts one more shared write. That one waits behind the exclusive
// write. Without the queue PostgreSQL gives it the row at once, and constant shared
// writes hold up the exclusive one until it times out.
func TestExclusiveWriteGetsItsTurn(t *testing.T) {
	t.Parallel()

	for _, exclusive := range exclusiveWrites() {
		for _, shared := range sharedWrites() {
			t.Run(exclusive.name+" before "+shared.name, func(t *testing.T) {
				t.Parallel()
				checkTurns(t, exclusive, shared)
			})
		}
	}
}

// checkTurns fails unless exclusive runs before the second write of shared.
func checkTurns(t *testing.T, exclusive, shared queuedWrite) {
	t.Helper()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	f := fx.MakeNamespace(t, "acme")
	turns := make(chan string, 2)
	done := make(chan error, 2)

	start := func(w queuedWrite, name string) {
		go func() {
			done <- w.run(t.Context(), fx.Store, f, func() error {
				turns <- name

				return nil
			})
		}()
	}

	err := shared.run(t.Context(), fx.Store, f, func() error {
		start(exclusive, "exclusive")
		waitForWaiters(t, fx.Store, 1, turns)
		start(shared, "shared")
		waitForWaiters(t, fx.Store, 2, turns)

		return nil
	})
	if err != nil {
		t.Fatalf("the first shared write: %v", err)
	}

	for range 2 {
		if err = <-done; err != nil {
			t.Fatalf("a waiting write: %v", err)
		}
	}

	if got := []string{<-turns, <-turns}; !slices.Equal(got, []string{"exclusive", "shared"}) {
		t.Fatalf("the writes ran in the order %v, want the exclusive one first", got)
	}
}

// waitForWaiters waits until want sessions of the database of s wait for a lock. It
// fails the test when a write gets its turn first. Each round trip is the pause between
// two asks.
func waitForWaiters(t *testing.T, s *Store, want int, turns <-chan string) {
	t.Helper()

	const ask = `SELECT count(*) FROM pg_stat_activity
		WHERE datname = current_database() AND cardinality(pg_blocking_pids(pid)) > 0`

	for {
		var waiting int
		if err := s.pool.QueryRow(t.Context(), ask).Scan(&waiting); err != nil {
			t.Fatalf("ask for the lock waiters: %v", err)
		}

		if waiting >= want {
			return
		}

		select {
		case name := <-turns:
			t.Fatalf("the %s write did not wait", name)
		default:
		}
	}
}

// TestSharedWritesRunTogether runs a shared write inside the time of another one. The
// queue does not order them.
func TestSharedWritesRunTogether(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	f := fx.MakeNamespace(t, "acme")

	err := fx.inFencedTx(t.Context(), f, func(*db.Queries) error {
		second := make(chan error, 1)

		go func() { second <- fx.inFencedTx(t.Context(), f, func(*db.Queries) error { return nil }) }()

		return <-second
	})
	if err != nil {
		t.Fatalf("two shared writes at the same time: %v", err)
	}
}

// TestQueueWithoutASearchPath empties the search path. The queue has no key there, so
// each form refuses the write.
func TestQueueWithoutASearchPath(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	f := fx.MakeNamespace(t, "acme")
	name := f.Namespace.String()

	forms := map[string]func(ctx context.Context, tx pgx.Tx) error{
		"exclusive": func(ctx context.Context, tx pgx.Tx) error {
			_, err := auditlock.Existing(ctx, auditlock.NewOpen(db.New(tx)), f.Namespace)

			return err
		},
		"shared": func(ctx context.Context, tx pgx.Tx) error {
			_, err := auditlock.LockShared(ctx, auditlock.NewOpen(db.New(tx)), f.Namespace)

			return err
		},
		"shared in the first round trip": func(ctx context.Context, tx pgx.Tx) error {
			read := writableRead{
				sql:   "SELECT 'normal'::text, 1::bigint, '{}'::text[] WHERE $1::text <> ''",
				order: "", fenceName: &name,
			}

			_, err := readWritableOrdered(ctx, tx, read, fx.binaryVersion)

			return err
		},
	}

	for form, take := range forms {
		tx, err := fx.pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin: %v", err)
		}

		// PostgreSQL finds a temporary table with an empty search path too. So the
		// statement that also reads the row does not fail before the check of the key.
		_, err = tx.Exec(t.Context(), `CREATE TEMPORARY TABLE namespaces (name text, failover_version bigint)
			ON COMMIT DROP`)
		if err != nil {
			t.Fatalf("make the temporary table: %v", err)
		}

		if _, err = tx.Exec(t.Context(), "SELECT set_config('search_path', '', true)"); err != nil {
			t.Fatalf("empty the search path: %v", err)
		}

		err = take(t.Context(), tx)
		rollbackTestTx(t, tx)

		if !errors.Is(err, auditlock.ErrNoQueue) {
			t.Errorf("the %s form with no search path = %v, want ErrNoQueue", form, err)
		}
	}
}

// TestOpenRefusals checks which transaction can take a namespace alone.
func TestOpenRefusals(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	fx.MakeNamespace(t, "acme")
	fx.MakeNamespace(t, "beta")

	var none auditlock.Open
	if _, err := auditlock.Existing(t.Context(), none, "acme"); !errors.Is(err, auditlock.ErrNotOpen) {
		t.Errorf("a lock with the zero Open = %v, want ErrNotOpen", err)
	}

	if _, err := auditlock.Existing(t.Context(), none.WithServerLock(), "acme"); !errors.Is(err, auditlock.ErrNotOpen) {
		t.Errorf("a lock with the zero Open and the lock of @server = %v, want ErrNotOpen", err)
	}

	both := func(open auditlock.Open) error {
		for _, ns := range []namespace.Name{"acme", "acme", "beta"} {
			if _, err := auditlock.Existing(t.Context(), open, ns); err != nil {
				return err
			}
		}

		return nil
	}

	if err := openTx(t.Context(), fx.inTx, both); !errors.Is(err, auditlock.ErrNotOpen) {
		t.Errorf("two namespaces without the lock of @server = %v, want ErrNotOpen", err)
	}

	upgrade := func(open auditlock.Open) error {
		if _, err := auditlock.LockShared(t.Context(), open, "acme"); err != nil {
			t.Errorf("the shared form: %v", err)
		}

		_, err := auditlock.Existing(t.Context(), open, "acme")

		return err
	}

	if err := openTx(t.Context(), fx.inTx, upgrade); !errors.Is(err, auditlock.ErrNotOpen) {
		t.Errorf("an exclusive lock after the shared one = %v, want ErrNotOpen", err)
	}

	if _, err := auditlock.LockShared(t.Context(), none, "acme"); !errors.Is(err, auditlock.ErrNotOpen) {
		t.Errorf("the shared form with the zero Open = %v, want ErrNotOpen", err)
	}

	err := fx.inServerAuditTx(t.Context(), func(tx serverAuditTx) error { return both(tx.open) })
	if err != nil {
		t.Errorf("two namespaces with the lock of @server = %v, want both locks", err)
	}
}

// namespaceRowLocks are the statements that name the table namespaces and lock a row,
// each with what makes the lock safe. A statement that is not here fails
// TestNamespaceRowLocksHaveTheQueue.
func namespaceRowLocks() map[string]string {
	return map[string]string{
		"LockNamespaceQueueExclusive": "takes the queue alone before it, in the same statement",
		"LockNamespaceQueueShared":    "takes the shared queue before it, in the same statement",
		"GetFailoverVersionForShare":  "only tests use it",
		"GetNamespaceForShare":        "a fenced write or lockEntryNamespace took the queue",
		"GetActiveJobFreeze":          "jobRunner.Write took the queue alone",
		"InsertJobFreeze":             "jobRunner.Write took the queue alone",

		"SetNamespaceOverrides":            "inFencedUpdateTx took the queue alone",
		"SetNamespaceOutputSharingDefault": "the caller has an auditlock.Tx",
		"SetNamespaceSourceFilter":         "the caller has an auditlock.Tx",

		"BumpFailoverVersions":  "the check for restores that ended runs it with no queue; a revocation can still meet it",
		"fenceRestored":         "the swap of a restore runs it with the lock of @server, in maintenance mode",
		"LockRestoredNamespace": "auditlock.Restored needs the lock of @server; only the swap of a restore uses it",
		"readStateAndFenceSQL":  "writableRead sends the shared queue before it",

		"CheckUploadWorkspace":               "locks the workspace only",
		"LockDeletedStackForHoldRelease":     "locks the stack only",
		"LockDeletedWorkspaceForHoldRelease": "locks the workspace only",
		"LockLiveSourceSnapshot":             "locks the source snapshot only",
		"LockSourceSnapshot":                 "locks the source snapshot only",
		"GetJobClaimForShare":                "locks the job and the operation only",
		"LockJobForClaimEnd":                 "locks the job only",
		"GetQuotaReservationForUpdate":       "locks the reservation only",
		"LockQuotaKey":                       "locks the quota key only: the namespace is in a condition",
		"GetTrustRulePrincipal":              "locks the principal only: the namespace is in a column",
		"GetExchangePrincipal":               "locks the principal only: the namespace is in a column",
	}
}

var (
	sqlComment = regexp.MustCompile(`(?m)--.*$`)
	rowLock    = regexp.MustCompile(`(?i)\bFOR\s+(?:NO\s+KEY\s+)?(?:UPDATE|SHARE|KEY\s+SHARE)\b`)
	changesRow = regexp.MustCompile(
		`(?i)\b(?:UPDATE|DELETE\s+FROM|MERGE\s+INTO)\s+(?:ONLY\s+)?"?namespaces\b|\.namespaces SET\b`,
	)
	replaceRow = regexp.MustCompile(`(?is)\bINSERT\s+INTO\s+"?namespaces\b.*\bDO\s+UPDATE\b`)
)

// canLockNamespaceRow reports whether text can lock a row of the table namespaces. It
// does not read which table a lock clause names: each text with a lock clause that also
// names the table counts, and namespaceRowLocks says what it locks.
func canLockNamespaceRow(text string) bool {
	text = sqlComment.ReplaceAllString(text, "")

	return changesRow.MatchString(text) || replaceRow.MatchString(text) ||
		rowLock.MatchString(text) && strings.Contains(strings.ToLower(text), "namespaces")
}

// TestNamespaceRowLocksHaveTheQueue reads each SQL text of the package and compares the
// ones that lock a row of the table namespaces with namespaceRowLocks. A row lock that
// skips the queue can hold up an exclusive writer without end.
func TestNamespaceRowLocksHaveTheQueue(t *testing.T) {
	t.Parallel()

	known := namespaceRowLocks()
	found := map[string]bool{}

	for name, text := range packageSQL(t) {
		if !canLockNamespaceRow(text) {
			continue
		}

		found[name] = true

		if known[name] == "" {
			t.Errorf(
				"%s locks a row of the table namespaces: take the write queue before it, and add it to namespaceRowLocks",
				name,
			)
		}
	}

	for name := range known {
		if !found[name] {
			t.Errorf("namespaceRowLocks names %s, and no such statement locks a row of the table namespaces", name)
		}
	}
}

// TestCanLockNamespaceRow gives canLockNamespaceRow one text of each kind.
func TestCanLockNamespaceRow(t *testing.T) {
	t.Parallel()

	cases := map[string]bool{
		"SELECT id FROM namespaces WHERE name = $1 FOR SHARE":                      true,
		"SELECT 1, (SELECT id FROM namespaces WHERE name = $1 for key share)":      true,
		"SELECT n.id FROM (SELECT id FROM namespaces) AS n FOR UPDATE":             true,
		"SELECT 1 FROM jobs, namespaces AS n FOR NO KEY UPDATE":                    true,
		`SELECT id FROM "namespaces" FOR UPDATE`:                                   true,
		"UPDATE namespaces SET overrides = $1":                                     true,
		"UPDATE ONLY namespaces SET overrides = $1":                                true,
		`UPDATE "namespaces" SET overrides = $1`:                                   true,
		"DELETE FROM namespaces":                                                   true,
		"INSERT INTO namespaces (id) VALUES ($1) ON CONFLICT (id) DO UPDATE SET x": true,
		"INSERT INTO namespaces (id) VALUES ($1)":                                  false,
		"SELECT id FROM namespaces WHERE name = $1 -- FOR UPDATE":                  false,
		"SELECT id FROM jobs FOR UPDATE":                                           false,
	}
	for text, want := range cases {
		if got := canLockNamespaceRow(text); got != want {
			t.Errorf("canLockNamespaceRow(%q) = %v, want %v", text, got, want)
		}
	}
}

// packageSQL returns each query of queries.sql by its name, and each string constant of
// the Go files of the package that can be SQL by the name of its declaration.
func packageSQL(t *testing.T) map[string]string {
	t.Helper()

	raw, err := os.ReadFile("queries.sql")
	if err != nil {
		t.Fatalf("read queries.sql: %v", err)
	}

	texts := map[string]string{}

	for _, block := range strings.Split(string(raw), "-- name: ")[1:] {
		name, _, _ := strings.Cut(block, " ")
		texts[name] = block
	}

	for path, file := range packageFiles(t) {
		// A text can be in more than one literal, so the literals of a declaration
		// count as one text.
		joined := map[string]string{}

		eachString(t, file, func(owner, text string) { joined[owner] += text })

		for owner, text := range joined {
			if canLockNamespaceRow(text) {
				texts[owner] = text
			}
		}

		if len(file.Decls) == 0 {
			t.Fatalf("%s has no declaration", path)
		}
	}

	return texts
}

// eachString calls yield with each string literal of file and the name of the constant or
// the function that holds it.
func eachString(t *testing.T, file *ast.File, yield func(owner, text string)) {
	t.Helper()

	for _, decl := range file.Decls {
		owner := ""

		ast.Inspect(decl, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.FuncDecl:
				owner = node.Name.Name
			case *ast.ValueSpec:
				if _, inFunc := decl.(*ast.FuncDecl); !inFunc {
					owner = node.Names[0].Name
				}
			case *ast.BasicLit:
				if node.Kind == token.STRING {
					yield(owner, unquote(t, node.Value))
				}
			default:
			}

			return true
		})
	}
}

// unquote returns the value of the string literal text.
func unquote(t *testing.T, text string) string {
	t.Helper()

	value, err := strconv.Unquote(text)
	if err != nil {
		t.Fatalf("unquote %s: %v", text, err)
	}

	return value
}

// packageFiles parses the Go files of the package that are not tests.
func packageFiles(t *testing.T) map[string]*ast.File {
	t.Helper()

	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("list the files: %v", err)
	}

	files := map[string]*ast.File{}

	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}

		file, parseErr := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if parseErr != nil {
			t.Fatalf("parse %s: %v", path, parseErr)
		}

		files[path] = file
	}

	return files
}

// TestOpenHasFewMakers reads the code of the package. Only the functions that begin a
// transaction make an auditlock.Open, and each caller of openTx and of runServerAuditTx
// gives a runner that locks no namespace. A runner such as inFencedTx holds the shared
// form, and an exclusive lock after it can deadlock. Only the swap of a restore uses
// auditlock.Restored, which has no queue and no time limit.
func TestOpenHasFewMakers(t *testing.T) {
	t.Parallel()

	for path, file := range packageFiles(t) {
		for _, decl := range file.Decls {
			fn, isFunc := decl.(*ast.FuncDecl)
			if !isFunc {
				continue
			}

			ast.Inspect(fn, func(n ast.Node) bool {
				if call, isCall := n.(*ast.CallExpr); isCall {
					checkOpenCall(t, path, fn, call)
				}

				return true
			})
		}
	}
}

// checkOpenCall fails the test when call in fn makes an auditlock.Open outside the known
// makers, or gives a runner that is not in the list.
func checkOpenCall(t *testing.T, path string, fn *ast.FuncDecl, call *ast.CallExpr) {
	t.Helper()

	makers := []string{".openTx", "*Store.inServerAuditTxHandle", "jobRunner.Write", "selfServiceRunner.run"}
	runners := []string{"inTx", "inControlTx", "inMinimumTx", "inSwapSharedTx", "run"}

	switch lastName(call.Fun) {
	case "NewOpen":
		if maker := receiverName(fn) + "." + fn.Name.Name; !slices.Contains(makers, maker) {
			t.Errorf("%s: %s makes an auditlock.Open; use openTx", path, maker)
		}
	case "Restored":
		restored := []string{".lockNamespacesInOrder", "restoreJobTx.UpdateJob", "restoreJobTx.AppendAudit"}
		if caller := receiverName(fn) + "." + fn.Name.Name; !slices.Contains(restored, caller) {
			t.Errorf("%s: %s locks a namespace with no queue and no limit; use auditlock.Fence", path, caller)
		}
	case "lockNamespacesInOrder":
		if caller := receiverName(fn) + "." + fn.Name.Name; caller != ".endRestoredSelfService" {
			t.Errorf("%s: %s takes the locks of a swap of a restore; use auditlock.Fence", path, caller)
		}
	case "openTx", "runServerAuditTx":
		if !slices.Contains(runners, lastName(call.Args[1])) {
			t.Errorf("%s: %s gives a runner that is not in the list %v", path, fn.Name.Name, runners)
		}
	default:
	}
}

// lastName returns the name of an identifier or the last part of a selector.
func lastName(e ast.Expr) string {
	switch node := e.(type) {
	case *ast.Ident:
		return node.Name
	case *ast.SelectorExpr:
		return node.Sel.Name
	default:
		return ""
	}
}

// receiverName returns the type of the receiver of fn, or an empty string for a function.
func receiverName(fn *ast.FuncDecl) string {
	if fn.Recv == nil {
		return ""
	}

	if star, isPointer := fn.Recv.List[0].Type.(*ast.StarExpr); isPointer {
		return "*" + lastName(star.X)
	}

	return lastName(fn.Recv.List[0].Type)
}
