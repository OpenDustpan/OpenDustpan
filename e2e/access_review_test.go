//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/principal"
)

// e2eReviewRow and e2eReview decode the access-review wire forms.
type e2eReviewRow struct {
	Via               *e2eReviewVia `json:"via"`
	RevokedAtMs       *int64        `json:"revokedAtMs"`
	LastAccessTracked *bool         `json:"lastAccessTracked"`
	LastAccessAtMs    *int64        `json:"lastAccessAtMs"`
	MemberCount       *int64        `json:"memberCount"`
	GrantedAtMs       *int64        `json:"grantedAtMs"`
	EffectiveFromMs   *int64        `json:"effectiveFromMs"`
	GrantID           string        `json:"grantID"`
	Subject           string        `json:"subject"`
	SubjectName       string        `json:"subjectName"`
	Holder            string        `json:"holder"`
	Source            string        `json:"source"`
	Rule              string        `json:"rule"`
	Role              string        `json:"role"`
	Object            string        `json:"object"`
	ObjectState       string        `json:"objectState"`
	InheritedFrom     string        `json:"inheritedFrom"`
	GrantedBy         string        `json:"grantedBy"`
	CanGrantAccess    bool          `json:"canGrantAccess"`
}

type e2eReviewVia struct {
	MemberUntilMs *int64 `json:"memberUntilMs"`
	Group         string `json:"group"`
	Member        string `json:"member"`
	MemberSubject string `json:"memberSubject"`
	MemberFromMs  int64  `json:"memberFromMs"`
}

type e2eReview struct {
	Total      *int64         `json:"total"`
	AsOfMs     *int64         `json:"asOfMs"`
	Grants     []e2eReviewRow `json:"grants"`
	NextCursor string         `json:"nextCursor"`
	// NextPageToken is the paging name of the grants of the caller.
	NextPageToken string `json:"nextPageToken"`
}

// e2eAccess and e2eAccessObjects decode the two forms of the access of the
// caller. MissingActions names each other grantable action that the caller
// does not hold on the object, with the roles that give it.
type e2eAccess struct {
	Object         string             `json:"object"`
	Actions        []string           `json:"actions"`
	Grants         []e2eGrant         `json:"grants"`
	MissingActions []e2eMissingAction `json:"missingActions"`
}

// e2eMissingAction is one missing action with the roles that give it.
type e2eMissingAction struct {
	Action    string       `json:"action"`
	GrantedBy e2eGrantedBy `json:"grantedBy"`
}

// e2eGrantedBy names the built-in and custom roles that give one action.
type e2eGrantedBy struct {
	BuiltInRoles []string `json:"builtInRoles"`
	CustomRoles  []string `json:"customRoles"`
}

type e2eAccessObjects struct {
	Objects       []e2eAccessObject `json:"objects"`
	Excluded      e2eAccessExcluded `json:"excluded"`
	NextPageToken string            `json:"nextPageToken"`
	Total         int64             `json:"total"`
	All           bool              `json:"all"`
}

// e2eAccessExcluded is the excluded part of a caller-access page: the
// namespaces that all=true does not cover.
type e2eAccessExcluded struct {
	Namespaces []string `json:"namespaces"`
}

type e2eAccessObject struct {
	Object string `json:"object"`
	Kind   string `json:"kind"`
}

// reviewFixture holds what the access-review steps made.
type reviewFixture struct {
	carol      e2ePrincipal
	reviewers  e2eGroup
	unitGrant  e2eGrant
	carolRef   string
	groupRef   string
	beforeAtMs int64
}

// TestAccessReview drives the access-review export and the access of the
// caller (ADR 52, decisions 10, 11 and 14) through the real binary, on each
// store. No CLI calls these routes, so the harness calls them with the
// bootstrap admin token.
func TestAccessReview(t *testing.T) {
	t.Parallel()

	fetcher := sharedFetcher(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	version := e2e.Pulumi().Single()
	if version == "" {
		t.Fatal("the Pulumi tool needs at least one version in its matrix")
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	cli, err := fetcher.Install(installCtx, e2e.Pulumi(), version)
	if err != nil {
		t.Fatalf("install %s %s: %v", e2e.Pulumi().Name, version, err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()
			runReviewOnStore(t, cli, db)
		})
	}
}

// runReviewOnStore runs the access-review steps on one store.
func runReviewOnStore(t *testing.T, cli e2e.Install, store e2e.Store) {
	t.Helper()

	if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
	}

	ctx := t.Context()
	env := e2e.NewEnvWithRealTimeSignIn(ctx, t, cli, store)

	checkReady(ctx, t, env)

	t.Run("housekeeping install restart", func(t *testing.T) {
		checkHousekeepingInstallRestart(ctx, t, env)
	})

	f := seedReview(ctx, t, env)

	checkReviewScopes(ctx, t, env, f)
	checkReviewPrincipal(ctx, t, env, f)
	checkReviewExpand(ctx, t, env, f)

	secret := carolToken(ctx, t, env, f)
	checkCallerGrants(ctx, t, env, secret, []string{
		"account-administrator @server via reviewers", "auditor review", "installation-operator @server",
		"maintainer pulumi:review/web/prod", "writer review via reviewers",
	})

	checkReviewHistory(ctx, t, env, f)

	// The revoke and the end of the membership take their grants off the
	// list of carol.
	checkCallerGrants(ctx, t, env, secret, []string{"auditor review", "installation-operator @server"})

	checkReviewRefusals(ctx, t, env)
	checkCallerAccess(ctx, t, env)
	checkCallerAccessRoles(ctx, t, env)

	t.Run("collection", func(t *testing.T) {
		checkCollectionReview(ctx, t, env)
	})
}

// seedReview makes a principal in a group, a namespace and five grants:
//
//   - installation-operator to carol on the installation,
//   - account-administrator to the group on the installation,
//   - writer to the group on the namespace,
//   - auditor to carol on the namespace,
//   - maintainer to carol on a unit.
func seedReview(ctx context.Context, t *testing.T, env *e2e.Env) reviewFixture {
	t.Helper()

	var f reviewFixture

	f.beforeAtMs = time.Now().UnixMilli() - 1

	principalCall(ctx, t, env, principalStep{
		http.MethodPost,
		"/api/server/principals",
		`{"subject":"` + e2e.SignInSubject("carol") + `","kind":"person"}`,
		http.StatusCreated,
	}, &f.carol)
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/groups", `{"name":"reviewers"}`, http.StatusCreated,
	}, &f.reviewers)
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/groups/" + f.reviewers.ID + "/members",
		`{"principalID":"` + f.carol.ID + `"}`, http.StatusCreated,
	}, nil)
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/namespaces", `{"name":"review"}`, http.StatusCreated,
	}, nil)
	createStack(ctx, t, env, "review/web/prod")

	f.carolRef = "principal:" + f.carol.ID
	f.groupRef = "group:" + f.reviewers.ID + "#member"

	for _, g := range []struct{ path, subject, role string }{
		{"/api/server/grants", f.carolRef, "installation-operator"},
		{"/api/server/grants", f.groupRef, "account-administrator"},
		{"/api/server/namespaces/review/grants", f.groupRef, "writer"},
		{"/api/server/namespaces/review/grants", f.carolRef, "auditor"},
	} {
		principalCall(ctx, t, env, principalStep{
			http.MethodPost, g.path, `{"subject":"` + g.subject + `","role":"` + g.role + `"}`, http.StatusCreated,
		}, nil)
	}

	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/namespaces/review/unit-grants?tool=pulumi&unit=web%2Fprod",
		`{"subject":"` + f.carolRef + `","role":"maintainer"}`, http.StatusCreated,
	}, &f.unitGrant)

	return f
}

// reviewOf reads every page of one export, two rows at a time, and returns
// the rows of grants. It checks the total of the first page, that the next
// pages answer none, that every page reads the snapshot of the first, and
// that the first page of an export with no subject holds one row for each
// of the two bootstrap admin tokens of the harness.
func reviewOf(ctx context.Context, t *testing.T, env *e2e.Env, path string, query url.Values) []e2eReviewRow {
	t.Helper()

	var (
		rows, tokens []e2eReviewRow
		total, asOf  *int64
	)

	query = maps.Clone(query)
	query.Set("limit", "2")

	for {
		var page e2eReview
		principalCall(ctx, t, env, principalStep{
			http.MethodGet, path + "?" + query.Encode(), "", http.StatusOK,
		}, &page)

		if query.Get("cursor") == "" {
			total, asOf = page.Total, page.AsOfMs
		} else if page.Total != nil || !sameMillis(page.AsOfMs, asOf) {
			t.Fatalf("%s next page = total %v as of %v, want no total and the time of the first page",
				path, page.Total, page.AsOfMs)
		}

		tokens = append(tokens, tokenRows(page.Grants)...)
		rows = append(rows, grantRows(page.Grants)...)

		if page.NextCursor == "" {
			break
		}

		query.Set("cursor", page.NextCursor)
	}

	read := reviewRead{path: path, total: total, rows: len(rows), tokens: len(tokens)}
	read.check(t, bootstrapRows(query))

	return rows
}

// reviewRead is what the pages of one export held: the total of the first
// page, and the count of the rows of grants and of bootstrap admin tokens.
type reviewRead struct {
	total  *int64
	path   string
	rows   int
	tokens int
}

// check checks the total against the rows, and the bootstrap rows against
// wantTokens.
func (r reviewRead) check(t *testing.T, wantTokens int) {
	t.Helper()

	if r.total == nil || *r.total != int64(r.rows+r.tokens) {
		t.Fatalf("%s total = %v, read %d rows", r.path, r.total, r.rows+r.tokens)
	}

	if r.tokens != wantTokens {
		t.Fatalf("%s bootstrap rows = %d, want %d", r.path, r.tokens, wantTokens)
	}
}

// tokenRows returns the rows of rows with a holder: the bootstrap admin
// tokens.
func tokenRows(rows []e2eReviewRow) []e2eReviewRow {
	return slices.DeleteFunc(slices.Clone(rows), func(r e2eReviewRow) bool { return r.Holder == "" })
}

// grantRows returns the rows of rows with no holder: the rows of grants.
func grantRows(rows []e2eReviewRow) []e2eReviewRow {
	return slices.DeleteFunc(slices.Clone(rows), func(r e2eReviewRow) bool { return r.Holder != "" })
}

// seedReviewOf returns the rows of reviewOf without the grants that the
// server gives to the housekeeping principals: on the installation at
// install, and on each namespace when it is created. A row counts as one of
// them only when it holds the role of the purpose of its principal.
func seedReviewOf(ctx context.Context, t *testing.T, env *e2e.Env, path string, query url.Values) []e2eReviewRow {
	t.Helper()

	roles := make(map[[2]string]bool)
	for _, p := range principal.HousekeepingPurposes() {
		roles[[2]string{"principal:" + p.ID(), p.InstallationRole()}] = p.ActsOnInstallation()
		roles[[2]string{"principal:" + p.ID(), p.NamespaceRole()}] = p.ActsInsideNamespace()
	}

	return slices.DeleteFunc(reviewOf(ctx, t, env, path, query), func(r e2eReviewRow) bool {
		return roles[[2]string{r.Subject, r.Role}]
	})
}

// bootstrapRows returns the count of the rows of bootstrap admin tokens in
// an export with query: one for each of the two tokens of the harness, or
// none with a subject filter.
func bootstrapRows(query url.Values) int {
	if query.Get("subject") != "" {
		return 0
	}

	return 2
}

// sameMillis reports whether a and b are both nil or the same time.
func sameMillis(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}

	return *a == *b
}

// reviewRoles returns "role@object<inheritedFrom" for each row, sorted:
// grants made in the same millisecond come in the order of their IDs.
func reviewRoles(rows []e2eReviewRow) []string {
	out := make([]string, 0, len(rows))
	for i := range rows {
		r := &rows[i]

		out = append(out, r.Role+"@"+r.Object+"<"+r.InheritedFrom)
	}

	slices.Sort(out)

	return out
}

// sorted returns a sorted copy of s.
func sorted(s ...string) []string {
	out := slices.Clone(s)
	slices.Sort(out)

	return out
}

// housekeepingInstallState is the install state that a restart must keep.
type housekeepingInstallState struct {
	grantIDs []string
	atMs     int64
}

// checkHousekeepingInstallRestart reads the install grants and their audit
// entries from a new installation, restarts the real binary on the same data,
// and proves that the same eight grants and eight entries remain.
func checkHousekeepingInstallRestart(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	if !e2e.UseBinaryServer() {
		t.Skip("the restart step needs E2E_SERVER=binary")
	}

	before := readHousekeepingInstallState(ctx, t, env)

	env.StopServer(ctx, t)
	env.StartServer(ctx, t)

	after := readHousekeepingInstallState(ctx, t, env)

	if !slices.Equal(before.grantIDs, after.grantIDs) || before.atMs != after.atMs {
		t.Fatalf("install state after a restart = %v at %d, want %v at %d",
			after.grantIDs, after.atMs, before.grantIDs, before.atMs)
	}
}

// readHousekeepingInstallState reads the eight install grants and the eight
// audit entries of the installation.
func readHousekeepingInstallState(ctx context.Context, t *testing.T, env *e2e.Env) housekeepingInstallState {
	t.Helper()

	state := readInstallGrantIDs(ctx, t, env)

	checkInstallAuditEntries(ctx, t, env, state)

	return state
}

// readInstallGrantIDs reads the install grant of each purpose that acts on
// the installation, and answers their IDs with their one shared time.
func readInstallGrantIDs(ctx context.Context, t *testing.T, env *e2e.Env) housekeepingInstallState {
	t.Helper()

	rows := reviewOf(ctx, t, env, "/api/dustpan/v1/access-review", url.Values{})

	var state housekeepingInstallState

	for _, purpose := range principal.HousekeepingPurposes() {
		if !purpose.ActsOnInstallation() {
			continue
		}

		found := findInstallGrant(t, rows, purpose)

		state.atMs = checkInstallTime(t, state.atMs, *found.GrantedAtMs)
		state.grantIDs = append(state.grantIDs, found.GrantID)
	}

	slices.Sort(state.grantIDs)

	return state
}

// checkInstallTime answers the one shared install time of at and want, and
// fails the test when they differ.
func checkInstallTime(t *testing.T, at, want int64) int64 {
	t.Helper()

	if at == 0 {
		return want
	}

	if at != want {
		t.Fatalf("install grant times = %d and %d, want one time", at, want)
	}

	return at
}

// checkInstallAuditEntries proves that the audit log of @server holds one
// install entry for each grant of state.
func checkInstallAuditEntries(ctx context.Context, t *testing.T, env *e2e.Env, state housekeepingInstallState) {
	t.Helper()

	entries := readAuditEntries(ctx, t, env, "@server")
	byObject := countInstallEntries(entries)

	if len(byObject) != len(state.grantIDs) {
		t.Fatalf("install audit objects = %d, want %d: %v", len(byObject), len(state.grantIDs), byObject)
	}

	for _, id := range state.grantIDs {
		if got := countInstallEntriesForGrant(byObject, id); got != 1 {
			t.Fatalf("install audit entries for grant %q = %d, want 1", id, got)
		}
	}
}

// countInstallEntries counts the install entries of the installation by their
// object.
func countInstallEntries(entries []auditListItem) map[string]int {
	byObject := map[string]int{}

	for i := range entries {
		entry := &entries[i]
		if entry.Subject != "@server" || entry.Reason != "housekeeping grants of the install" {
			continue
		}

		byObject[entry.Object]++
	}

	return byObject
}

// countInstallEntriesForGrant answers how many of the install entries name
// the grant id.
func countInstallEntriesForGrant(byObject map[string]int, id string) int {
	found := 0

	for object, count := range byObject {
		if strings.HasPrefix(object, "grant:"+id+" ") {
			found += count
		}
	}

	return found
}

// findInstallGrant returns the current install grant of purpose.
func findInstallGrant(t *testing.T, rows []e2eReviewRow, purpose principal.HousekeepingPurpose) *e2eReviewRow {
	t.Helper()

	var found *e2eReviewRow

	for i := range rows {
		row := &rows[i]

		if row.Subject != "principal:"+purpose.ID() || row.Role != purpose.InstallationRole() ||
			row.Object != "@server" {
			continue
		}

		if found != nil {
			t.Fatalf("install grants of %q = 2, want 1", purpose.Name())
		}

		found = row
	}

	if found == nil {
		t.Fatalf("install grants of %q = 0, want 1", purpose.Name())
	}

	if found.GrantedBy != "@server" {
		t.Fatalf("install grant of %q granted by %q, want @server", purpose.Name(), found.GrantedBy)
	}

	if found.GrantedAtMs == nil || *found.GrantedAtMs <= 0 {
		t.Fatalf("install grant of %q granted at %v, want a time greater than 0", purpose.Name(), found.GrantedAtMs)
	}

	if found.RevokedAtMs != nil {
		t.Fatalf("install grant of %q revoked at %d, want none", purpose.Name(), *found.RevokedAtMs)
	}

	return found
}

// checkReviewScopes reads the snapshot of each scope. A scope lists the
// grants on its object and inside it, and the grants with data access on
// the objects that contain it.
func checkReviewScopes(ctx context.Context, t *testing.T, env *e2e.Env, f reviewFixture) {
	t.Helper()

	for _, c := range []struct {
		path  string
		query url.Values
		want  []string
	}{
		{"/api/dustpan/v1/access-review", url.Values{}, sorted(
			"installation-operator@@server<", "site-administrator@@server<", "account-administrator@@server<",
			"writer@review<", "auditor@review<", "maintainer@pulumi:review/web/prod<",
		)},
		{"/api/dustpan/v1/namespaces/review/access-review", url.Values{}, sorted(
			"account-administrator@@server<@server", "site-administrator@@server<@server",
			"writer@review<", "auditor@review<", "maintainer@pulumi:review/web/prod<",
		)},
		{"/api/dustpan/v1/namespaces/review/unit-access-review", url.Values{"tool": {"pulumi"}, "unit": {"web/prod"}}, sorted(
			"account-administrator@@server<@server", "site-administrator@@server<@server",
			"writer@review<review", "auditor@review<review",
			"maintainer@pulumi:review/web/prod<",
		)},
	} {
		got := reviewRoles(seedReviewOf(ctx, t, env, c.path, c.query))
		if !slices.Equal(got, c.want) {
			t.Fatalf("%s rows = %q, want %q", c.path, got, c.want)
		}
	}

	rows := seedReviewOf(ctx, t, env, "/api/dustpan/v1/access-review", url.Values{})
	for i := range rows {
		// The site administrator of the fresh sessions is not part of the seed.
		if rows[i].GrantID == "grt-e2e-fresh-admin" {
			continue
		}

		checkReviewRow(t, f, &rows[i])
	}
}

// checkReviewRow checks the fields of one current row of the seed.
func checkReviewRow(t *testing.T, f reviewFixture, r *e2eReviewRow) {
	t.Helper()

	if !isCarolRow(f, r) && !isGroupRow(f, r) {
		t.Fatalf("row = %+v, want carol with a tracked last access, or reviewers with 1 member", r)
	}

	if r.GrantedAtMs == nil || *r.GrantedAtMs < f.beforeAtMs || r.GrantedBy == "" || r.RevokedAtMs != nil ||
		r.ObjectState != "live" || r.CanGrantAccess != (r.Role == "account-administrator") {
		t.Fatalf("row = %+v, want a current grant made after %d on a live object", r, f.beforeAtMs)
	}
}

// isCarolRow reports whether r is a row of carol. No token of carol was
// used yet, so a principal row is tracked with no last access time.
func isCarolRow(f reviewFixture, r *e2eReviewRow) bool {
	return r.Subject == f.carolRef && r.SubjectName == e2e.SignInSubject("carol") && r.LastAccessTracked != nil &&
		*r.LastAccessTracked && r.LastAccessAtMs == nil && r.MemberCount == nil
}

// isGroupRow reports whether r is a row of the group with its one member.
// A group row has no last access field.
func isGroupRow(f reviewFixture, r *e2eReviewRow) bool {
	return r.Subject == f.groupRef && r.SubjectName == "reviewers" && r.MemberCount != nil &&
		*r.MemberCount == 1 && r.LastAccessTracked == nil && r.LastAccessAtMs == nil
}

// checkReviewPrincipal filters the export to one principal: its own grants
// and, with via set, the grants of its groups.
func checkReviewPrincipal(ctx context.Context, t *testing.T, env *e2e.Env, f reviewFixture) {
	t.Helper()

	rows := reviewOf(ctx, t, env, "/api/dustpan/v1/access-review", url.Values{"subject": {f.carolRef}})
	if len(rows) != 5 {
		t.Fatalf("rows of carol = %q, want 5", reviewRoles(rows))
	}

	via := 0

	for i := range rows {
		r := &rows[i]

		if r.Subject == f.groupRef {
			if r.Via == nil || r.Via.Group != f.groupRef || r.Via.MemberUntilMs != nil {
				t.Fatalf("group row of carol = %+v, want via %s", r, f.groupRef)
			}

			via++
		} else if r.Via != nil {
			t.Fatalf("own row of carol = %+v, want no via", r)
		}
	}

	if via != 2 {
		t.Fatalf("rows of carol through a group = %d, want 2", via)
	}

	group := reviewOf(
		ctx,
		t,
		env,
		"/api/dustpan/v1/namespaces/review/access-review",
		url.Values{"subject": {f.groupRef}},
	)
	want := sorted("account-administrator@@server<@server", "writer@review<")
	if got := reviewRoles(group); !slices.Equal(got, want) {
		t.Fatalf("rows of the group = %q", got)
	}
}

// checkReviewExpand reads the export of the namespace with each member of
// a group in its own row.
func checkReviewExpand(ctx context.Context, t *testing.T, env *e2e.Env, f reviewFixture) {
	t.Helper()

	rows := reviewOf(ctx, t, env, "/api/dustpan/v1/namespaces/review/access-review", url.Values{"expand": {"members"}})

	members := 0

	for i := range rows {
		r := &rows[i]
		if r.Subject != f.groupRef {
			continue
		}

		if r.Via == nil || r.Via.Member != f.carolRef || r.Via.MemberSubject != e2e.SignInSubject("carol") ||
			r.EffectiveFromMs == nil ||
			*r.EffectiveFromMs < r.Via.MemberFromMs {
			t.Fatalf("expanded row = %+v, want carol through the group", r)
		}

		members++
	}

	if members != 2 {
		t.Fatalf("expanded rows of the group = %d, want 2", members)
	}
}

// checkReviewHistory revokes a grant and removes the member, then reads the
// snapshot and the history.
func checkReviewHistory(ctx context.Context, t *testing.T, env *e2e.Env, f reviewFixture) {
	t.Helper()

	revoke := "/api/server/namespaces/review/unit-grants/" + f.unitGrant.ID + "?tool=pulumi&unit=web%2Fprod"
	principalCall(ctx, t, env, principalStep{http.MethodDelete, revoke, "", http.StatusNoContent}, nil)
	principalCall(ctx, t, env, principalStep{
		http.MethodDelete, "/api/server/groups/" + f.reviewers.ID + "/members/" + f.carol.ID, "", http.StatusNoContent,
	}, nil)

	if rows := seedReviewOf(ctx, t, env, "/api/dustpan/v1/access-review", url.Values{}); len(rows) != 5 {
		t.Fatalf("snapshot after the revoke = %q, want 5 rows, with the site administrator of the fresh sessions",
			reviewRoles(rows))
	}

	carol := url.Values{"subject": {f.carolRef}}
	if rows := reviewOf(ctx, t, env, "/api/dustpan/v1/access-review", carol); len(rows) != 2 {
		t.Fatalf("snapshot of carol after she left = %q, want her 2 own rows", reviewRoles(rows))
	}

	window := url.Values{
		"from": {strconv.FormatInt(f.beforeAtMs, 10)},
		"to":   {strconv.FormatInt(time.Now().UnixMilli()+1, 10)},
	}

	rows := seedReviewOf(ctx, t, env, "/api/dustpan/v1/access-review", window)
	if len(rows) != 6 {
		t.Fatalf("history = %q, want 6 rows, with the site administrator of the fresh sessions", reviewRoles(rows))
	}

	revoked := 0

	for i := range rows {
		r := &rows[i]

		if r.RevokedAtMs != nil {
			revoked++

			if r.GrantID != f.unitGrant.ID {
				t.Fatalf("revoked row = %+v, want %s", r, f.unitGrant.ID)
			}
		}
	}

	if revoked != 1 {
		t.Fatalf("revoked rows in the history = %d, want 1", revoked)
	}

	checkDeletedUnitInHistory(ctx, t, env, f, window)

	window.Set("subject", f.carolRef)

	checkCarolHistory(ctx, t, env, window)
}

// checkCarolHistory reads the history of carol: every membership ended,
// and every row tracked with a last access time, since she called with her
// token.
func checkCarolHistory(ctx context.Context, t *testing.T, env *e2e.Env, window url.Values) {
	t.Helper()

	rows := reviewOf(ctx, t, env, "/api/dustpan/v1/access-review", window)
	for i := range rows {
		r := &rows[i]

		if r.Via != nil && r.Via.MemberUntilMs == nil {
			t.Fatalf("history row of carol = %+v, want the end of her membership", r)
		}

		if r.LastAccessTracked == nil || !*r.LastAccessTracked || r.LastAccessAtMs == nil {
			t.Fatalf("history row of carol = %+v, want a tracked last access with a time", r)
		}
	}
}

// checkReviewRefusals sends the queries that the export refuses.
func checkReviewRefusals(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	for _, query := range []string{
		"from=1", "to=2", "from=5&to=5", "from=x&to=2", "subject=carol", "limit=0", "cursor=%21",
	} {
		principalCall(ctx, t, env, principalStep{
			http.MethodGet, "/api/dustpan/v1/access-review?" + query, "", http.StatusBadRequest,
		}, nil)
	}

	principalCall(ctx, t, env, principalStep{
		http.MethodGet, "/api/dustpan/v1/namespaces/missing/access-review", "", http.StatusNotFound,
	}, nil)
}

// checkCallerAccess reads the access of the caller on one object and by
// object kind. The bootstrap admin holds every action through no grant.
func checkCallerAccess(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	var one e2eAccess
	principalCall(ctx, t, env, principalStep{
		http.MethodGet, "/api/dustpan/v1/me/access?object=review", "", http.StatusOK,
	}, &one)

	if one.Object != "review" || len(one.Actions) == 0 || len(one.Grants) != 0 {
		t.Fatalf("access on review = %+v, want every action and no grant", one)
	}

	var kinds e2eAccessObjects
	principalCall(ctx, t, env, principalStep{
		http.MethodGet, "/api/dustpan/v1/me/access/objects?type=unit&pageSize=10", "", http.StatusOK,
	}, &kinds)

	if !kinds.All || len(kinds.Objects) != 0 || kinds.Total != 0 {
		t.Fatalf("access by type = %+v, want all", kinds)
	}

	for _, path := range []string{
		"/api/dustpan/v1/me/access",
		"/api/dustpan/v1/me/access?object=review&type=unit",
		"/api/dustpan/v1/me/access?object=a%20b",
		"/api/dustpan/v1/me/access/objects",
		"/api/dustpan/v1/me/access/objects?type=group",
		"/api/dustpan/v1/me/access/objects?type=unit&action=nope",
		"/api/dustpan/v1/me/access/objects?type=unit&limit=1",
	} {
		principalCall(ctx, t, env, principalStep{http.MethodGet, path, "", http.StatusBadRequest}, nil)
	}
}

// checkCallerAccessRoles proves what a refused caller learns about the
// roles that give a missing action: erin holds no grant, so the missing
// unit:read-secrets lists the built-in roles that give it and the custom
// role that gives it.
func checkCallerAccessRoles(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/namespaces", `{"name":"roles"}`, http.StatusCreated,
	}, nil)

	var revealer e2eRole
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/roles", `{"name":"secret-revealer","actions":["unit:read-secrets"]}`,
		http.StatusCreated,
	}, &revealer)

	var erin e2ePrincipal
	principalCall(ctx, t, env, principalStep{
		http.MethodPost,
		"/api/server/principals",
		`{"subject":"` + e2e.SignInSubject("erin") + `","kind":"person"}`,
		http.StatusCreated,
	}, &erin)

	erinSecret := callerToken(ctx, t, env, erin.ID)

	// The built-in roles that hold unit:read-secrets, in catalog order.
	builtIn := []string{"secret-viewer", "writer", "maintainer", "admin", "account-administrator", "site-administrator"}

	got := callerAccessAs(ctx, t, env, erinSecret, "/api/dustpan/v1/me/access?object=roles")
	if got.Object != "roles" || len(got.Actions) != 0 || len(got.Grants) != 0 {
		t.Fatalf("access of erin on roles = %+v, want no action and no grant", got)
	}

	checkRoleGrantedBy(t, got, roleGrantedByWant{
		action: "unit:read-secrets", builtIn: builtIn, custom: []string{revealer.ID},
	})
}

// callerToken returns the secret of a personal token that the person
// principalID makes after a sign-in.
func callerToken(ctx context.Context, t *testing.T, env *e2e.Env, principalID string) string {
	t.Helper()

	return env.PersonalToken(ctx, t, principalID, "roles").Secret
}

// callerAccessAs reads the access of the caller of secret on path.
func callerAccessAs(ctx context.Context, t *testing.T, env *e2e.Env, secret, path string) e2eAccess {
	t.Helper()

	status, body, err := env.ServerAPIStatusAs(ctx, secret, http.MethodGet, path, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("GET %s = %d, %v (%s), want 200", path, status, err, body)
	}

	var out e2eAccess
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}

	return out
}

// roleGrantedByWant is one expected missing action: its built-in roles and
// its custom roles.
type roleGrantedByWant struct {
	action  string
	builtIn []string
	custom  []string
}

// checkRoleGrantedBy fails unless access names the missing action of want
// with its built-in roles and its custom roles.
func checkRoleGrantedBy(t *testing.T, access e2eAccess, want roleGrantedByWant) {
	t.Helper()

	for i := range access.MissingActions {
		m := &access.MissingActions[i]
		if m.Action != want.action {
			continue
		}

		if !slices.Equal(m.GrantedBy.BuiltInRoles, want.builtIn) ||
			!slices.Equal(m.GrantedBy.CustomRoles, want.custom) {
			t.Fatalf(
				"missing %s = built-in %q custom %q, want built-in %q custom %q",
				m.Action, m.GrantedBy.BuiltInRoles, m.GrantedBy.CustomRoles,
				want.builtIn, want.custom,
			)
		}

		return
	}

	t.Fatalf("missing actions = %+v, want %s", access.MissingActions, want.action)
}

// carolToken returns the secret of a personal token that carol makes after
// a sign-in.
func carolToken(ctx context.Context, t *testing.T, env *e2e.Env, f reviewFixture) string {
	t.Helper()

	return env.PersonalToken(ctx, t, f.carol.ID, "review").Secret
}

// checkCallerGrants reads the grants of the caller of secret two rows a
// page, and fails unless they are want, sorted, each as its role, its
// object and the group it comes through. The bootstrap admin holds none,
// and a bad cursor answers 400.
func checkCallerGrants(ctx context.Context, t *testing.T, env *e2e.Env, secret string, want []string) {
	t.Helper()

	var got []string

	path := "/api/dustpan/v1/me/grants?pageSize=2"

	for page := 0; path != ""; page++ {
		doc := callerGrantsCall(ctx, t, env, secret, path)

		if (page == 0) != (doc.Total != nil) || (doc.Total != nil && *doc.Total != int64(len(want))) {
			t.Fatalf("page %d total = %v, want %d on the first page only", page, doc.Total, len(want))
		}

		got = append(got, callerGrantRows(doc)...)

		path = ""
		if doc.NextPageToken != "" {
			path = "/api/dustpan/v1/me/grants?pageSize=2&pageToken=" + doc.NextPageToken
		}
	}

	slices.Sort(got)

	if !slices.Equal(got, want) {
		t.Fatalf("grants of the caller = %q, want %q", got, want)
	}

	var admin e2eReview
	principalCall(ctx, t, env, principalStep{
		http.MethodGet, "/api/dustpan/v1/me/grants", "", http.StatusOK,
	}, &admin)

	if admin.Total == nil || *admin.Total != 0 || len(admin.Grants) != 0 {
		t.Fatalf("grants of the bootstrap admin = %+v, want none", admin)
	}

	bad := "/api/dustpan/v1/me/grants?pageToken=%21"

	status, body, err := env.ServerAPIStatusAs(ctx, secret, http.MethodGet, bad, "")
	if err != nil || status != http.StatusBadRequest {
		t.Fatalf("bad cursor = %d, %v (%s), want 400", status, err, body)
	}
}

// callerGrantRows returns each row of doc as its role, its object and the
// name of the group it comes through.
func callerGrantRows(doc e2eReview) []string {
	out := make([]string, 0, len(doc.Grants))

	for i := range doc.Grants {
		r := &doc.Grants[i]
		row := r.Role + " " + r.Object

		if r.Via != nil {
			row += " via " + r.SubjectName
		}

		out = append(out, row)
	}

	return out
}

// callerGrantsCall sends one GET of path with the token secret, fails
// unless it answers 200, and returns the decoded answer.
func callerGrantsCall(ctx context.Context, t *testing.T, env *e2e.Env, secret, path string) e2eReview {
	t.Helper()

	status, body, err := env.ServerAPIStatusAs(ctx, secret, http.MethodGet, path, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("GET %s = %d, %v (%s), want 200", path, status, err, body)
	}

	var out e2eReview
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}

	return out
}

// checkDeletedUnitInHistory deletes the stack of the revoked unit grant:
// the history still shows the grant, on a deleted object with its name.
func checkDeletedUnitInHistory(ctx context.Context, t *testing.T, env *e2e.Env, f reviewFixture, window url.Values) {
	t.Helper()

	status, body, err := env.APIStatus(ctx, http.MethodDelete, "/api/stacks/review/web/prod", "")
	if err != nil || status != http.StatusNoContent {
		t.Fatalf("delete stack = %d, %v (%s), want 204", status, err, body)
	}

	window = maps.Clone(window)
	window.Set("to", strconv.FormatInt(time.Now().UnixMilli()+1, 10))

	rows := reviewOf(ctx, t, env, "/api/dustpan/v1/access-review", window)
	for i := range rows {
		r := &rows[i]
		if r.GrantID == f.unitGrant.ID && (r.ObjectState != "deleted" || r.Object != "pulumi:review/web/prod") {
			t.Fatalf("grant on the deleted stack = %+v, want pulumi:review/web/prod, deleted", r)
		}
	}
}
