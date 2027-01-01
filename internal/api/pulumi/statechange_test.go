package pulumi_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/stack"
)

const (
	importPath  = "/api/stacks/acme/web/prod/import"
	restorePath = "/api/stacks/acme/web/prod/restore/1"
)

// importBody returns the body of an import of deployment.
func importBody(deployment string) string {
	return `{"version":3,"deployment":` + deployment + `}`
}

// seedDeployment saves deployment as the next version of the stack of f.
func seedDeployment(t *testing.T, f updateFixture, deployment string) {
	t.Helper()

	in := stack.CheckpointInput{
		Features: nil, Deployment: []byte(deployment), SchemaVersion: 3, Sequence: 0, Invalid: false,
	}

	if _, err := f.updates.Import(t.Context(), f.ref, "tester", in); err != nil {
		t.Fatalf("seed a state: %v", err)
	}
}

// budgetFixture is guardedFixture with a body budget of n bytes.
func budgetFixture(t *testing.T, guard stategate.Guard, n int64) updateFixture {
	t.Helper()

	return newUpdateFixtureWithAuthenticator(t, allowAll(), tokenAuthenticator{}, fixtureOptions{
		gate: bodygate.New(n), manual: nil, jobs: nil, checker: nil, limit: 0, cutoff: 0, replayer: nil, guard: guard,
		placer: nil, placement: nil,
	})
}

const (
	twoResources = `{"resources":[{"urn":"urn:a"},{"urn":"urn:b"}]}`
	oneResource  = `{"resources":[{"urn":"urn:a"}]}`
)

// TestImportAndRestoreGiveTheStateChange proves that the gates get the count
// and the removed URNs of an import and of a restore.
func TestImportAndRestoreGiveTheStateChange(t *testing.T) {
	t.Parallel()

	for path, body := range map[string]string{importPath: importBody(oneResource), restorePath: ""} {
		guard := newStateGuard(gate.ResultAllow, nil)
		f := guardedFixture(t, guard)

		seedDeployment(t, f, oneResource)
		seedDeployment(t, f, twoResources)

		if status, answer := f.doUpdate(t, accessRequest(http.MethodPost, path, body)); status != http.StatusOK {
			t.Fatalf("%s = %d %s, want 200", path, status, answer)
		}

		seen := guard.checks()
		if len(seen) != 1 || seen[0].State == nil || seen[0].State.Current == "" ||
			seen[0].State.Resources != 1 || !slices.Equal(seen[0].State.Removed, []string{"urn:b"}) {
			t.Errorf("%s: checks = %+v, want one with 1 resource and urn:b removed", path, seen)
		}
	}
}

// TestImportOfAnUnreadableStateIsRefused proves that a state whose resources
// the server cannot count is refused with a denied entry, that no gate sees an
// empty fact, and that a state over a bound has the code of a limit.
func TestImportOfAnUnreadableStateIsRefused(t *testing.T) {
	t.Parallel()

	const twice = `{"resources":[{"urn":"urn:a"}],"Resources":[]}`

	deep := `{"other":` + strings.Repeat("[", stack.MaxStateDepth+1) + strings.Repeat("]", stack.MaxStateDepth+1) + `}`

	tests := []struct {
		name, current, next, path, code, reason string
	}{
		{
			"an import of an ambiguous state", oneResource, importBody(twice), importPath, "gate.unavailable",
			"the new state: ",
		},
		{
			"an import of a deep state", oneResource, importBody(deep), importPath, "gate.limit",
			"the new state: it nests deeper than 100 levels",
		},
		{
			"an import over an ambiguous state", twice, importBody(oneResource), importPath, "gate.unavailable",
			"the current state: ",
		},
		{
			"a restore of a deep state", deep, "", restorePath, "gate.limit",
			"the new state: it nests deeper than 100 levels",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			guard := newStateGuard(gate.ResultAllow, nil)
			f := guardedFixture(t, guard)
			seedDeployment(t, f, tc.current)

			status, answer := f.doUpdate(t, accessRequest(http.MethodPost, tc.path, tc.next))
			if status != http.StatusForbidden || !strings.Contains(answer, `"errorCode":"`+tc.code+`"`) {
				t.Errorf("answer = %d %s, want 403 %s", status, answer, tc.code)
			}

			if !strings.Contains(answer, tc.reason) || strings.Contains(answer, "urn:a") {
				t.Errorf("answer = %s, want the reason %q and no value of the state", answer, tc.reason)
			}

			if n := len(guard.checks()); n != 0 {
				t.Errorf("%d gate checks, want none for a state that the server did not read", n)
			}

			assertNothingWritten(t, f)
		})
	}
}

// assertNothingWritten checks that the stack holds only its first state and that
// the audit log holds one denied entry.
func assertNothingWritten(t *testing.T, f updateFixture) {
	t.Helper()

	if deniedCount(f) != 1 || latestVersion(t, f) != 1 {
		t.Errorf("%d denied entries and version %d, want 1 and 1", deniedCount(f), latestVersion(t, f))
	}
}

// TestImportThatTheServiceRefusesKeepsItsAnswer proves that an input that the
// import refuses gets the answer of the import and not one of a gate.
func TestImportThatTheServiceRefusesKeepsItsAnswer(t *testing.T) {
	t.Parallel()

	guard := newStateGuard(gate.ResultAllow, nil)
	f := guardedFixture(t, guard)

	status, body := f.doUpdate(t, accessRequest(http.MethodPost, importPath, importBody(`[]`)))
	if status != http.StatusBadRequest {
		t.Errorf("import of an array = %d %s, want 400", status, body)
	}

	status, body = f.doUpdate(t, accessRequest(http.MethodPost, restorePath, ""))
	if status != http.StatusNotFound {
		t.Errorf("restore of a version with no state = %d %s, want 404", status, body)
	}

	if n := len(guard.checks()); n != 0 {
		t.Errorf("%d gate checks, want none", n)
	}
}

// changingGuard allows each write, and saves another state before it answers,
// as a second client does between the decision and the write.
type changingGuard struct {
	*stateGuard

	change func()
}

func (g changingGuard) GuardStateWrite(ctx context.Context, w gate.StateWrite) (gate.Decision, error) {
	g.change()

	return g.stateGuard.GuardStateWrite(ctx, w)
}

// TestWriteOverAnotherStateIsRefused proves that an import and a restore write
// only over the state that the gates read.
func TestWriteOverAnotherStateIsRefused(t *testing.T) {
	t.Parallel()

	for path, body := range map[string]string{importPath: importBody(oneResource), restorePath: ""} {
		var f updateFixture

		f = guardedFixture(t, changingGuard{
			stateGuard: newStateGuard(gate.ResultAllow, nil), change: func() { seedDeployment(t, f, twoResources) },
		})
		seedDeployment(t, f, oneResource)

		status, answer := f.doUpdate(t, accessRequest(http.MethodPost, path, body))
		if status != http.StatusConflict || !strings.Contains(answer, "run the command again") {
			t.Errorf("%s = %d %s, want 409 that says to run the command again", path, status, answer)
		}

		if n := deniedCount(f); n != 1 {
			t.Errorf("%s: %d denied entries, want 1", path, n)
		}

		if cp, err := f.updates.Export(t.Context(), f.ref); err != nil || string(cp.Deployment) != twoResources {
			t.Errorf("%s: state = %s, %v, want the state of the other client", path, cp.Deployment, err)
		}
	}
}

// TestStateReadNeedsTheBodyBudget proves that the read of the stored states
// counts against the memory budget, that a budget that is full now answers 503,
// that one that is too small names the setting, and that the read frees it.
func TestStateReadNeedsTheBodyBudget(t *testing.T) {
	t.Parallel()

	small := budgetFixture(t, newStateGuard(gate.ResultAllow, nil), 60)
	seedDeployment(t, small, oneResource)

	status, body := small.doUpdate(t, accessRequest(http.MethodPost, restorePath, ""))
	if status != http.StatusRequestEntityTooLarge || !strings.Contains(body, "--max-body-bytes-in-flight") {
		t.Errorf("restore with a small budget = %d %s, want 413 that names the setting", status, body)
	}

	if n := deniedCount(small); n != 1 {
		t.Errorf("%d denied entries for a budget that is too small, want 1", n)
	}

	const capacity = 1 << 20

	budget := bodygate.New(capacity)
	f := newUpdateFixtureWithAuthenticator(t, allowAll(), tokenAuthenticator{}, fixtureOptions{
		gate: budget, manual: nil, jobs: nil, checker: nil, limit: 0, cutoff: 0, replayer: nil,
		guard: newStateGuard(gate.ResultAllow, nil), placer: nil, placement: nil,
	})
	seedDeployment(t, f, oneResource)

	held, err := budget.Open(
		httptest.NewRecorder(),
		httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", http.NoBody),
		"another caller",
		capacity,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	if err := held.Charge(capacity); err != nil {
		t.Fatal(err)
	}

	status, body = f.doUpdate(t, accessRequest(http.MethodPost, restorePath, ""))
	if status != http.StatusServiceUnavailable {
		t.Errorf("restore with a full budget = %d %s, want 503", status, body)
	}

	held.Release()

	if status, body = f.doUpdate(t, accessRequest(http.MethodPost, restorePath, "")); status != http.StatusOK {
		t.Errorf("restore with a free budget = %d %s, want 200", status, body)
	}

	if held := budget.InFlight(); held != 0 {
		t.Errorf("%d bytes held after the requests, want 0", held)
	}
}

// slowBody is a body whose read runs into the read deadline.
type slowBody struct{}

func (slowBody) Read([]byte) (int, error) { return 0, os.ErrDeadlineExceeded }

// deadlines records the read deadlines that a handler sets, and refuses them
// with err.
type deadlines struct {
	*httptest.ResponseRecorder

	set []time.Time
	err error
}

func (d *deadlines) SetReadDeadline(at time.Time) error {
	d.set = append(d.set, at)

	return d.err
}

// sendImport sends an import with body to f and records the deadlines.
func sendImport(t *testing.T, f updateFixture, body io.Reader, deadlineErr error) *deadlines {
	t.Helper()

	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, importPath, body)
	r = r.WithContext(
		context.WithValue(r.Context(), http.ServerContextKey, &http.Server{ReadHeaderTimeout: time.Second}),
	)
	r.Header.Set("Authorization", "token "+accessRequest(http.MethodPost, importPath, "").Access)

	w := &deadlines{ResponseRecorder: httptest.NewRecorder(), set: nil, err: deadlineErr}
	f.handler.ServeHTTP(w, r)

	return w
}

// TestSlowImportIsRefused proves that the read of the body has a deadline and
// follows the shared body budget: a body that stops before it starts, in the
// middle or after a whole value answers 503 with Retry-After, writes no audit
// entry and writes no state.
func TestSlowImportIsRefused(t *testing.T) {
	t.Parallel()

	for _, start := range []string{"", `{"version":3,`, importBody(oneResource)} {
		f := guardedFixture(t, newStateGuard(gate.ResultAllow, nil))

		slow := sendImport(t, f, io.MultiReader(strings.NewReader(start), slowBody{}), nil)
		if slow.Code != http.StatusServiceUnavailable || slow.Header().Get("Retry-After") == "" ||
			!strings.Contains(slow.Body.String(), "the request body arrived too slowly") {
			t.Errorf("slow import after %q = %d %s, want 503 with Retry-After and the body budget text",
				start, slow.Code, slow.Body)
		}

		if len(slow.set) == 0 || slow.set[len(slow.set)-1].IsZero() {
			t.Errorf("deadlines of a slow import = %v, want a final deadline that stays", slow.set)
		}

		if deniedCount(f) != 0 || latestVersion(t, f) != 0 {
			t.Errorf("%d denied entries and version %d, want none and no state", deniedCount(f), latestVersion(t, f))
		}
	}
}

// TestImportBodyHasATimeLimit proves that a connection that takes no deadline
// writes no state, and that the deadline ends after a whole read.
func TestImportBodyHasATimeLimit(t *testing.T) {
	t.Parallel()

	guard := newStateGuard(gate.ResultAllow, nil)
	f := guardedFixture(t, guard)

	none := sendImport(t, f, strings.NewReader(importBody(oneResource)), http.ErrNotSupported)
	if none.Code != http.StatusBadRequest || len(none.set) == 0 {
		t.Errorf("import with no deadline = %d after %d tries, want 400 after arming fails", none.Code, len(none.set))
	}

	if latestVersion(t, f) != 0 || len(guard.checks()) != 0 {
		t.Errorf("version %d and %d gate checks, want no state and no check", latestVersion(t, f), len(guard.checks()))
	}

	whole := sendImport(t, f, strings.NewReader(importBody(oneResource)), nil)
	if whole.Code != http.StatusOK {
		t.Errorf("import = %d %s, want 200", whole.Code, whole.Body)
	}

	if len(whole.set) < 2 || whole.set[0].IsZero() || !whole.set[len(whole.set)-1].IsZero() {
		t.Errorf("deadlines of an import = %v, want one that ends", whole.set)
	}
}

// TestImportWithTheGatesOffReadsNoState proves that a server whose gates are
// off writes over a state that the fact read would refuse.
func TestImportWithTheGatesOffReadsNoState(t *testing.T) {
	t.Parallel()

	f := guardedFixture(t, nil)
	seedDeployment(t, f, `{"resources":[{"urn":"urn:a"}],"resources":[]}`)

	got := sendImport(t, f, strings.NewReader(importBody(oneResource)), nil)
	if got.Code != http.StatusOK {
		t.Errorf("import = %d %s, want 200", got.Code, got.Body)
	}
}

// TestImportCountsItsOwnBody proves that an import whose body and current state
// never fit together answers 413 that names the setting, and not a 503 that says
// to try again: the bytes of the body count too.
func TestImportCountsItsOwnBody(t *testing.T) {
	t.Parallel()

	body := importBody(oneResource)

	f := budgetFixture(t, newStateGuard(gate.ResultAllow, nil), int64(len(body))+storedSizeOf(oneResource)-1)
	seedDeployment(t, f, oneResource)

	status, answer := f.doUpdate(t, accessRequest(http.MethodPost, importPath, body))
	if status != http.StatusRequestEntityTooLarge || !strings.Contains(answer, "--max-body-bytes-in-flight") {
		t.Errorf("import = %d %s, want 413 that names the setting", status, answer)
	}
}

// storedSizeOf returns the size of deployment. A read of it reserves more, because
// it holds the stored bytes too.
func storedSizeOf(deployment string) int64 { return int64(len(deployment)) }

// TestTheReserveLastsUntilTheWrite proves that the memory of the stored states
// stays reserved while the write runs, because a restore reads its source again,
// and that each end of the request frees all of it.
func TestTheReserveLastsUntilTheWrite(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		path, body string
		result     gate.Result
		want       int
		// states is the count of stored states that the write holds.
		states int64
	}{
		{restorePath, "", gate.ResultAllow, http.StatusOK, 2},
		{importPath, importBody(oneResource), gate.ResultAllow, http.StatusOK, 1},
		{restorePath, "", gate.ResultDeny, http.StatusForbidden, 0},
		{importPath, importBody(oneResource), gate.ResultDeny, http.StatusForbidden, 0},
	} {
		budget := bodygate.New(1 << 20)
		f := newUpdateFixtureWithAuthenticator(t, allowAll(), tokenAuthenticator{}, fixtureOptions{
			gate: budget, manual: nil, jobs: nil, checker: nil, limit: 0, cutoff: 0, replayer: nil,
			guard: newStateGuard(tc.result, nil), placer: nil, placement: nil,
		})
		seedDeployment(t, f, oneResource)

		var during int64

		f.mem.onPut = func() { during = budget.InFlight() }

		status, body := f.doUpdate(t, accessRequest(http.MethodPost, tc.path, tc.body))
		if status != tc.want {
			t.Errorf("%s = %d %s, want %d", tc.path, status, body, tc.want)
		}

		if during < tc.states*storedSizeOf(oneResource) || budget.InFlight() != 0 {
			t.Errorf("%s with %s: %d bytes held in the write and %d after it, want %d states and 0",
				tc.path, tc.result, during, budget.InFlight(), tc.states)
		}
	}
}
