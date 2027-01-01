//go:build e2e

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/webauthntest"
)

const (
	recoveryPage = "docs/guides/nobody-can-sign-in.md"
	// recoveryAdmin is the user name of the new administrator of step 4.
	recoveryAdmin = "recovery-admin"
	// recoveryBlocked is a password that the rules refuse: it holds the name
	// of the product.
	recoveryBlocked = "violet-dustpan-tin-81-ledger"
	// deleteNewUser is a text of the block of step 8 that deletes the new user.
	deleteNewUser = "jq -r .principal new-admin.json"
)

// TestNobodyCanSignInGuide runs the shell blocks of the guide "Nobody can sign
// in" as they stand on the page. The test plays the operator: it stops and
// starts the server where the page says so, and it types the passwords. The
// shell runs as the shell of an operator does, so a block that fails does not
// stop the next one. The SQLite cases together run every block and see every
// row of the audit table of the page.
func TestNobodyCanSignInGuide(t *testing.T) {
	t.Parallel()

	needRecoveryTools(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	page := readRecoveryPage(t)
	cases := recoveryCases()
	seen := newRecoverySeen()

	t.Cleanup(func() { seen.check(t, page, cases) })

	for _, c := range cases {
		if !slices.Contains(databases, c.store) {
			continue
		}

		t.Run(string(c.store)+"/"+c.name, func(t *testing.T) {
			t.Parallel()

			if c.store == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			c.run(&recoveryRun{
				env: c.env(t.Context(), t, c.store), page: page, seen: seen, work: t.TempDir(), fresh: c.fresh,
			}, t)
			seen.finish(c.store)
		})
	}
}

// needRecoveryTools skips the test when the host has no tool that the page
// needs.
func needRecoveryTools(t *testing.T) {
	t.Helper()

	for _, tool := range []string{"curl", "jq", "bash"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("the page needs %s: %v", tool, err)
		}
	}
}

// recoveryCase is one row of the first table of the page on one store. fresh
// tells that the fresh step is on before the recovery.
type recoveryCase struct {
	env   func(ctx context.Context, tb testing.TB, store e2e.Store) *e2e.Env
	run   func(r *recoveryRun, t *testing.T)
	store e2e.Store
	name  string
	fresh bool
}

// recoveryCases returns the cases of the test. PostgreSQL has only the cases
// that differ there: the server runs during the host command.
func recoveryCases() []recoveryCase {
	local, sso := e2e.NewRecoveryEnv, e2e.NewRecoveryEnvWithSignIn
	lite, pg := e2e.StoreSQLite, e2e.StorePostgres

	return []recoveryCase{
		{store: lite, name: "password, fresh off", fresh: false, env: local, run: (*recoveryRun).lostPassword},
		{store: lite, name: "password, fresh on", fresh: true, env: local, run: (*recoveryRun).lostPassword},
		{store: lite, name: "passkey, fresh on", fresh: true, env: local, run: (*recoveryRun).lostPasskey},
		{store: lite, name: "provider works, fresh on", fresh: true, env: sso, run: (*recoveryRun).lostGrant},
		{store: lite, name: "provider broken, fresh on", fresh: true, env: sso, run: (*recoveryRun).brokenProvider},
		{store: lite, name: "stored provider", fresh: false, env: local, run: (*recoveryRun).brokenStoredProvider},
		{
			store: lite, name: "stored provider of the last administrator", fresh: false, env: local,
			run: (*recoveryRun).lastStoredProvider,
		},
		{
			store: lite, name: "provider in wrong hands, maintenance mode", fresh: false, env: local,
			run: (*recoveryRun).hostileProvider,
		},
		{
			store: lite, name: "provider in wrong hands, no password sign-in", fresh: false, env: local,
			run: (*recoveryRun).hostileProviderWithNoPassword,
		},
		{store: pg, name: "password, fresh off", fresh: false, env: local, run: (*recoveryRun).lostPassword},
		{store: pg, name: "provider broken, fresh on", fresh: true, env: sso, run: (*recoveryRun).brokenProvider},
	}
}

// recoverySeen collects what the cases ran and saw.
type recoverySeen struct {
	blocks   map[string]bool
	entries  map[string]bool
	finished map[e2e.Store]int
	mu       sync.Mutex
}

func newRecoverySeen() *recoverySeen {
	return &recoverySeen{
		blocks: map[string]bool{}, entries: map[string]bool{}, finished: map[e2e.Store]int{}, mu: sync.Mutex{},
	}
}

func (s *recoverySeen) block(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.blocks[text] = true
}

func (s *recoverySeen) entry(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.entries[key] = true
}

func (s *recoverySeen) finish(store e2e.Store) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.finished[store]++
}

// check fails the test when a block of the page did not run, or when no case
// saw an entry of the audit table. It checks nothing when a SQLite case did
// not finish, for example in a run of one case only.
func (s *recoverySeen) check(t *testing.T, page recoveryGuide, cases []recoveryCase) {
	t.Helper()

	s.mu.Lock()
	defer s.mu.Unlock()

	want := sqliteCases(cases)
	if s.finished[e2e.StoreSQLite] != want {
		t.Logf("%d of %d SQLite cases finished: no check of the whole page", s.finished[e2e.StoreSQLite], want)

		return
	}

	for section, blocks := range page.blocks {
		for _, b := range blocks {
			if !s.blocks[b] {
				t.Errorf("no case ran this block of section %s:\n%s", section, b)
			}
		}
	}

	for _, row := range page.audit {
		for _, action := range row.actions {
			if !s.entries[row.subject+" "+action] {
				t.Errorf("no case saw the action %s of the subject %s of the audit table", action, row.subject)
			}
		}
	}
}

// sqliteCases returns the number of the cases on SQLite.
func sqliteCases(cases []recoveryCase) int {
	n := 0

	for _, c := range cases {
		if c.store == e2e.StoreSQLite {
			n++
		}
	}

	return n
}

// recoveryGuide is the page: its shell blocks by the number of the section,
// and the rows of its audit table.
type recoveryGuide struct {
	blocks map[string][]string
	audit  []recoveryAuditRow
}

// recoveryAuditRow is one row of the audit table: the first cell, and the
// actions of the second one.
type recoveryAuditRow struct {
	subject string
	actions []string
}

// recoveryRun is one run of the guide: the server, the page, the directory of
// the shell, and whether the fresh step is on before the recovery.
type recoveryRun struct {
	env   *e2e.Env
	seen  *recoverySeen
	page  recoveryGuide
	work  string
	fresh bool
}

// recoveryStep names the blocks of one section to run, each by a text that
// only this block of the section holds, the values of the placeholders, and
// the lines that the operator types.
type recoveryStep struct {
	values  map[string]string
	section string
	blocks  []string
	typed   []string
	// ended tells that the temporary administrator ended, so the session of
	// the last sign_in sends the requests.
	ended bool
}

// pageStep returns the step that runs the blocks of the section.
func pageStep(section string, blocks ...string) recoveryStep {
	return recoveryStep{section: section, blocks: blocks, values: map[string]string{}, typed: nil, ended: false}
}

// with returns s with the value of a placeholder.
func (s recoveryStep) with(name, value string) recoveryStep {
	s.values = maps.Clone(s.values)
	s.values[name] = value

	return s
}

// afterEnd returns s with the requests of the session of the last sign_in.
func (s recoveryStep) afterEnd() recoveryStep {
	s.ended = true

	return s
}

// types returns s with the lines that the operator types.
func (s recoveryStep) types(lines ...string) recoveryStep {
	s.typed = lines

	return s
}

// readRecoveryPage reads the page.
func readRecoveryPage(t *testing.T) recoveryGuide {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(repoRoot(t), recoveryPage))
	if err != nil {
		t.Fatal(err)
	}

	guide := recoveryGuide{blocks: map[string][]string{}, audit: nil}

	parts := regexp.MustCompile(`(?m)^## (\d+)\. .*$`).FindAllStringSubmatchIndex(string(raw), -1)
	block := regexp.MustCompile("(?ms)^```sh\n(.*?\n)```$")

	for i, at := range parts {
		end := len(raw)
		if i+1 < len(parts) {
			end = parts[i+1][0]
		}

		for _, m := range block.FindAllStringSubmatch(string(raw[at[1]:end]), -1) {
			section := string(raw[at[2]:at[3]])
			guide.blocks[section] = append(guide.blocks[section], m[1])
		}
	}

	guide.audit = recoveryAuditTable(string(raw))
	if len(guide.audit) == 0 {
		t.Fatal("the page has no audit table")
	}

	return guide
}

// recoveryAuditTable returns the rows of the table with the subjects and the
// actions.
func recoveryAuditTable(page string) []recoveryAuditRow {
	_, table, _ := strings.Cut(page, "| Subject | Action | Step |\n| --- | --- | --- |\n")
	quoted := regexp.MustCompile("`([^`]+)`")

	var rows []recoveryAuditRow

	for line := range strings.Lines(table) {
		cells := strings.Split(line, "|")
		if len(cells) != 5 {
			break
		}

		row := recoveryAuditRow{subject: strings.TrimSpace(cells[1]), actions: nil}
		for _, m := range quoted.FindAllStringSubmatch(cells[2], -1) {
			row.actions = append(row.actions, m[1])
		}

		rows = append(rows, row)
	}

	return rows
}

// find returns the one block of the section that holds text.
func (g recoveryGuide) find(t *testing.T, section, text string) string {
	t.Helper()

	var found []string

	for _, b := range g.blocks[section] {
		if strings.Contains(b, text) {
			found = append(found, b)
		}
	}

	if len(found) != 1 {
		t.Fatalf("%d blocks of section %s hold %q, want 1", len(found), section, text)
	}

	return found[0]
}

// script returns the text of the shell for s: the blocks of section 1, which
// only set the shell up, and then the blocks of s.
func (r *recoveryRun) script(t *testing.T, s recoveryStep) string {
	t.Helper()

	var script strings.Builder

	for _, b := range r.page.blocks["1"] {
		r.seen.block(b)
		script.WriteString(strings.ReplaceAll(b, "https://dustpan.example", r.env.URL))
	}

	if s.ended {
		b := r.page.find(t, "8", "temp_api() {")
		r.seen.block(b)
		script.WriteString(b)
	}

	for _, text := range s.blocks {
		b := r.page.find(t, s.section, text)
		r.seen.block(b)

		for name, value := range s.values {
			b = strings.ReplaceAll(b, name, value)
		}

		script.WriteString(b)
	}

	// The passkey routes need a public URL with the host name localhost, and the
	// certificate of the test proxy names only its address. So curl uses the
	// address, and the Origin header has the public URL.
	if r.env.HasSignIn() {
		return script.String()
	}

	return strings.ReplaceAll(script.String(), "Origin: $SERVER", "Origin: "+r.env.PasskeyOrigin(t))
}

// shell runs s in a new shell with no "set -e", as an operator does, and
// returns the output and the error output.
func (r *recoveryRun) shell(t *testing.T, s recoveryStep) shellOutput {
	t.Helper()

	if err := os.WriteFile(filepath.Join(r.work, "step.sh"), []byte(r.script(t, s)), 0o600); err != nil {
		t.Fatal(err)
	}

	run := exec.CommandContext(t.Context(), "bash", "step.sh")
	run.Dir = r.work
	run.Stdin = strings.NewReader(strings.Join(s.typed, "\n") + "\n")
	run.Env = []string{
		"PATH=" + filepath.Dir(r.env.ServerBinary(t)) + ":" + os.Getenv("PATH"),
		"HOME=" + r.work,
		"CURL_CA_BUNDLE=" + r.env.CABundle(),
		"DUSTPAN_ALLOW_INSECURE_DATABASE=true",
	}

	var out, errOut bytes.Buffer

	run.Stdout, run.Stderr = &out, &errOut

	// The exit status is that of the last command only, so the callers read
	// the output.
	err := run.Run()

	return shellOutput{out: out.String(), errOut: errOut.String(), err: err}
}

// shellOutput is what one shell wrote.
type shellOutput struct {
	err    error
	out    string
	errOut string
}

// shellFailure matches the error of a command in the error output of a shell.
var shellFailure = regexp.MustCompile(`curl: \(|jq: |diff: |step\.sh: line`)

// passes runs s and fails unless each command passed and the output holds each
// text of want.
func (r *recoveryRun) passes(t *testing.T, s recoveryStep, want ...string) string {
	t.Helper()

	got := r.shell(t, s)
	if got.err != nil || shellFailure.MatchString(got.errOut) {
		t.Fatalf("section %s, blocks %v: %v\n%s\n%s", s.section, s.blocks, got.err, got.out, got.errOut)
	}

	for _, w := range want {
		if !strings.Contains(got.out, w) {
			t.Fatalf("section %s, blocks %v: output = %s, want %s", s.section, s.blocks, got.out, w)
		}
	}

	return got.out
}

// fails runs s and fails unless the shell shows want as one error, and no
// success after it.
func (r *recoveryRun) fails(t *testing.T, s recoveryStep, want string) {
	t.Helper()

	got := r.shell(t, s)
	if strings.Count(got.errOut, want) != 1 || len(shellFailure.FindAllString(got.errOut, -1)) > 1 {
		t.Fatalf("section %s, blocks %v: errors = %s, want one with %s", s.section, s.blocks, got.errOut, want)
	}

	if out := strings.TrimSpace(got.out); out != "" {
		t.Fatalf("section %s, blocks %v: output after an error = %s, want none", s.section, s.blocks, out)
	}
}

// temporaryAdministrator runs step 2. The server has its usual options again
// when it returns.
func (r *recoveryRun) temporaryAdministrator(t *testing.T) {
	t.Helper()

	// SQLite needs the stop for the command. With PostgreSQL, the server runs.
	stop := r.env.Store() == e2e.StoreSQLite

	if stop {
		r.env.StopServer(t.Context(), t)
	}

	r.passes(t, pageStep("2", "read -rs", "create-temp-admin").types(r.env.DatabaseURL(t)),
		"The temporary administrator ends at 20")

	if stop {
		r.env.StartServer(t.Context(), t)
	}

	r.passes(t, pageStep("2", "freshAuthEnabled"), `"value": `+strconv.FormatBool(r.fresh))
}

// restart starts the server again with the change of its options.
func (r *recoveryRun) restart(t *testing.T, change func()) {
	t.Helper()

	r.env.StopServer(t.Context(), t)
	change()
	r.env.StartServer(t.Context(), t)
}

// freshOff runs step 3 for the fresh step, when it is on.
func (r *recoveryRun) freshOff(t *testing.T) {
	t.Helper()

	if r.fresh {
		r.restart(t, func() { r.env.SetFreshAuthEnabled("false") })
	}
}

// usualFresh puts the usual option of the fresh step back, when step 3 changed
// it.
func (r *recoveryRun) usualFresh(t *testing.T) {
	t.Helper()

	if r.fresh {
		r.restart(t, func() { r.env.SetFreshAuthEnabled("") })
	}
}

// newUser runs the first part of step 4 and returns the new person.
func (r *recoveryRun) newUser(t *testing.T) localPerson {
	t.Helper()

	r.passes(t, pageStep("4", "> new-admin.json"), `"subject": "local:lus-`)

	raw, err := os.ReadFile(filepath.Join(r.work, "dustpan-recovery", "new-admin.json"))
	if err != nil {
		t.Fatal(err)
	}

	var p localPerson
	if err := json.Unmarshal(raw, &p); err != nil || p.Principal == "" {
		t.Fatalf("decode the new administrator: %v", err)
	}

	return p
}

// newAdministrator gives the user of newUser the role and a password.
func (r *recoveryRun) newAdministrator(t *testing.T) {
	t.Helper()

	r.passes(t, pageStep("4", "site-administrator"), `"role": "site-administrator"`)
	r.passes(t, pageStep("4", "new_password").types(e2ePassword, e2ePassword), "The password is set.")
	r.passes(t, pageStep("4", "sign_in").types(e2ePassword), recoveryAdmin+" is signed in and sees ")
}

// localPerson is the part of a new local user that the test reads.
type localPerson struct {
	Principal string `json:"principal"`
	Subject   string `json:"subject"`
}

// provesPassword is the proof of step 8 for the local user name.
func (r *recoveryRun) provesPassword(t *testing.T, name, password string) {
	t.Helper()

	out := r.passes(t, pageStep("8", "sign_in").with("<user name>", name).types(password))
	if !regexp.MustCompile(`is signed in and sees [1-9]\d* grants\.`).MatchString(out) {
		t.Fatalf("sign in as %s: output = %s, want a number of grants above 0", name, out)
	}
}

// checkAuditLog runs the block that reads the audit log. Each entry since the
// host command must be in the table of the page.
func (r *recoveryRun) checkAuditLog(t *testing.T) {
	t.Helper()

	lines := strings.Split(strings.TrimSpace(r.passes(t, pageStep("8", "pageSize=200"))), "\n")
	first := 0

	for i, line := range lines {
		if strings.Contains(line, "\t@host\tserver:manage-principals\t") {
			first = i
		}
	}

	if first == 0 {
		t.Fatalf("the audit log does not show the host command:\n%s", strings.Join(lines, "\n"))
	}

	for _, line := range lines[:first+1] {
		r.checkAuditEntry(t, line)
	}
}

// checkAuditEntry checks one line of the audit log against the table.
func (r *recoveryRun) checkAuditEntry(t *testing.T, line string) {
	t.Helper()

	cells := strings.Split(line, "\t")
	if len(cells) != 5 || !regexp.MustCompile(`^20\d\d-\S+Z$`).MatchString(cells[0]) {
		t.Fatalf("the line %q has no time, subject, action, object and outcome", line)
	}

	// The page explains the sweeps of the server under the table.
	if strings.HasPrefix(cells[1], "housekeeping:") {
		return
	}

	subject := recoverySubject(cells[1])
	found := false

	for _, row := range r.page.audit {
		if strings.Contains(row.subject, subject) && slices.Contains(row.actions, cells[2]) {
			found = true

			r.seen.entry(row.subject + " " + cells[2])
		}
	}

	if !found {
		t.Errorf("the audit table does not explain the entry %s", line)
	}
}

// recoverySubject returns the text that the audit table uses for the subject.
func recoverySubject(subject string) string {
	for _, prefix := range []string{"ins-", "local:lus-"} {
		if strings.HasPrefix(subject, prefix) {
			return "`" + prefix + "` and an ID"
		}
	}

	if slices.Contains([]string{"@host", "recovery-temp", "sign-in:local"}, subject) {
		return "`" + subject + "`"
	}

	if subject == "" || strings.HasPrefix(subject, "@") || !strings.Contains(subject, ":") {
		return "an unknown subject " + subject
	}

	return "A person of the provider"
}

// endTemporaryAdministrator runs the parts of step 8 that read the audit log
// and delete the temporary administrator.
func (r *recoveryRun) endTemporaryAdministrator(t *testing.T) {
	t.Helper()

	r.checkAuditLog(t)
	r.checkPrivateFiles(t)

	token := r.temporaryToken(t)

	r.passes(t, pageStep("8", "TEMP_ADMIN="), "The temporary administrator is deleted.")

	status, _, err := r.env.ServerAPIStatusAs(t.Context(), token, http.MethodGet, "/api/server/grants", "")
	if err != nil || status != http.StatusUnauthorized {
		t.Errorf("the temporary administrator after the clean-up = %d, %v; want 401", status, err)
	}
}

// endSession runs the parts of step 8 for an administrator who stays and has
// the session of this shell: the newest entries and the sign-out.
func (r *recoveryRun) endSession(t *testing.T) {
	t.Helper()

	r.passes(t, pageStep("8", "pageSize=10\""), "\tserver:manage-principals\tprincipal:")
	r.passes(t, pageStep("8", "sign-out"), "The session ended.")
	r.fails(t, pageStep("8", "sign-out"), "curl: (")
}

// private returns the directory of step 1.
func (r *recoveryRun) private() string {
	return filepath.Join(r.work, "dustpan-recovery")
}

// checkPrivateFiles proves that only the operator can read the files.
func (r *recoveryRun) checkPrivateFiles(t *testing.T) {
	t.Helper()

	err := filepath.WalkDir(r.private(), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		info, err := d.Info()
		if err != nil {
			return fmt.Errorf("read the mode of %s: %w", path, err)
		}

		if info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has the mode %s, want no access for others", path, info.Mode())
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// serverDown runs the two deletions of step 8 while the server is down. The
// shell must keep the files, because they hold the only copy of the token.
func (r *recoveryRun) serverDown(t *testing.T) {
	t.Helper()

	r.env.StopServer(t.Context(), t)

	got := r.shell(t, pageStep("8", "TEMP_ADMIN=", "rm -r"))
	for _, want := range []string{"The temporary administrator is NOT deleted.", "still exists. Delete it first."} {
		if !strings.Contains(got.errOut, want) {
			t.Errorf("clean-up with no server: errors = %s, want %s", got.errOut, want)
		}
	}

	if got.out != "" {
		t.Errorf("clean-up with no server: output = %s, want none", got.out)
	}

	if r.temporaryToken(t) == "" {
		t.Error("clean-up with no server: the token is gone")
	}

	r.env.StartServer(t.Context(), t)
}

// temporaryToken reads the token of the temporary administrator from the file
// of step 2.
func (r *recoveryRun) temporaryToken(t *testing.T) string {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(r.work, "dustpan-recovery", "temp-admin.txt"))
	if err != nil {
		t.Fatal(err)
	}

	token, _ := parseHostOutput(t, string(raw))

	return token
}

// enableFreshStep turns the fresh step on when the row asks for it.
func (r *recoveryRun) enableFreshStep(t *testing.T) {
	t.Helper()

	if r.fresh {
		r.env.EnableFreshAuth(t.Context(), t)
	}
}

// firstAdministrator makes the local user alice the first administrator.
func (r *recoveryRun) firstAdministrator(t *testing.T) (localClient, signedInPerson) {
	t.Helper()

	c := localClient{env: r.env, browser: r.env.BrowserClient(t)}
	alice := signInAlice(t, c)

	offered := c.send(t, http.MethodPost, firstAdminPath, firstAdminOfferBody(alice.principal), asAdmin())
	offered.want(t, "offer", http.StatusCreated, "")

	var offer firstAdminOffer
	if err := json.Unmarshal([]byte(offered.body), &offer); err != nil {
		t.Fatalf("decode the offer: %v", err)
	}

	c.send(t, http.MethodPost, firstAdminRedeem, `{"code":"`+offer.Code+`"}`, asBrowser(alice.csrf)).
		want(t, "redeem", http.StatusOK, "")

	return c, alice
}

// lostPassword runs the rows of a lost password: steps 1, 2, 4, 5 and 8, and
// step 3 with the fresh step on. The operator makes the mistakes that the page
// speaks of.
func (r *recoveryRun) lostPassword(t *testing.T) {
	t.Helper()

	_, alice := r.firstAdministrator(t)
	r.enableFreshStep(t)
	r.temporaryAdministrator(t)
	r.newUser(t)

	if r.fresh {
		// The operator forgot step 3.
		r.fails(t, pageStep("4", "site-administrator"), "mfa.fresh-step-required")
		r.freshOff(t)
	}

	r.newAdministrator(t)

	r.passes(t, pageStep("5", ".principals[]"), alice.principal)
	r.passes(t, pageStep("5", "> reset.json").with("<principal ID>", alice.principal))

	if !r.fresh {
		// The rules refuse the new password, so alice cannot sign in yet.
		r.fails(t, pageStep("5", "new_password").types(recoveryBlocked, recoveryBlocked), "password.blocked")
		r.fails(t, pageStep("5", "new_password").types(e2eNewPassword, e2ePassword), "are not the same")
		r.fails(t, pageStep("8", "sign_in").with("<user name>", "alice").types(recoveryBlocked),
			"local-user.sign-in-failed")
	}

	r.passes(t, pageStep("5", "new_password").types(e2eNewPassword, e2eNewPassword), "The password is set.")

	if !r.fresh {
		// The operator sends the code of the new user a second time.
		r.fails(t, pageStep("4", "new_password").types(e2ePassword, e2ePassword), "local-user.code-invalid")
	}

	r.usualFresh(t)
	r.passes(t, pageStep("8", "diff"), "The fresh step is as before.")
	r.provesPassword(t, "alice", e2eNewPassword)

	if !r.fresh && r.env.Store() == e2e.StoreSQLite {
		r.serverDown(t)
	}

	r.passes(t, pageStep("8", deleteNewUser), "The new user is deleted.")
	r.endTemporaryAdministrator(t)
	r.endSession(t)
	r.deletesFiles(t)

	r.signsIn(t, "alice", e2eNewPassword, alice.subject)
	r.refused(t, recoveryAdmin, "local-user.sign-in-failed")
}

// signsIn proves that the local user name signs in with password and reads the
// grants of the installation, and returns the client and the session.
func (r *recoveryRun) signsIn(t *testing.T, name, password, subject string) (localClient, string) {
	t.Helper()

	c := localClient{env: r.env, browser: r.env.BrowserClient(t)}
	c.send(t, http.MethodPost, "/api/dustpan/v1/sign-in/password",
		`{"userName":"`+name+`","password":"`+password+`"}`, asBrowser("")).
		want(t, "sign in as "+name, http.StatusNoContent, "")

	csrf := c.readSession(t, subject)
	c.send(t, http.MethodGet, "/api/server/grants", "", asBrowser(csrf)).
		want(t, "read the grants as "+name, http.StatusOK, "")

	return c, csrf
}

// refused proves that the password sign-in of the local user name fails with
// code.
func (r *recoveryRun) refused(t *testing.T, name, code string) {
	t.Helper()

	c := localClient{env: r.env, browser: r.env.BrowserClient(t)}

	a := c.send(t, http.MethodPost, "/api/dustpan/v1/sign-in/password",
		`{"userName":"`+name+`","password":"`+e2ePassword+`"}`, asBrowser(""))
	if a.code != code {
		t.Fatalf("sign in as %s = %d %q, want %q", name, a.status, a.code, code)
	}
}

// lostPasskey runs the row of a lost passkey: steps 1, 2, 3, 4, 6 and 8. The new
// account then takes a new passkey.
func (r *recoveryRun) lostPasskey(t *testing.T) {
	t.Helper()

	c, alice := r.firstAdministrator(t)
	addPasskey(t, c, &alice, webauthntest.New("localhost", r.env.PasskeyOrigin(t)), r.credential(t, alice.principal))

	r.enableFreshStep(t)

	// The password still signs in, and the person cannot add a new passkey.
	old, csrf := r.signsIn(t, "alice", e2ePassword, alice.subject)
	old.send(t, http.MethodPost, "/api/dustpan/v1/me/passkeys/register/begin", "", asBrowser(csrf)).
		want(t, "add a passkey to the old account", http.StatusForbidden, "mfa.fresh-step-required")

	r.temporaryAdministrator(t)
	r.freshOff(t)
	person := r.newUser(t)
	r.newAdministrator(t)

	r.passes(t, pageStep("6", "-X DELETE").with("<principal ID>", alice.principal))

	r.usualFresh(t)
	r.passes(t, pageStep("8", "diff"), "The fresh step is as before.")
	r.provesPassword(t, recoveryAdmin, e2ePassword)

	// The session of the new administrator can end the recovery too.
	r.passes(t, pageStep("8", "TEMP_ADMIN=").afterEnd(), "The temporary administrator is deleted.")
	r.fails(t, pageStep("8", "rm -r"), "The new user of step 4 still exists.")
	r.passes(t, pageStep("8", "The new user stays."), "The new user stays.")
	r.deletesFiles(t)
	r.refused(t, "alice", "local-user.sign-in-failed")

	next, csrf := r.signsIn(t, recoveryAdmin, e2ePassword, person.Subject)
	addPasskey(t, next, &signedInPerson{principal: person.Principal, subject: person.Subject, csrf: csrf},
		webauthntest.New("localhost", r.env.PasskeyOrigin(t)), r.credential(t, person.Principal))
}

// credential returns a new credential of the software authenticator.
func (r *recoveryRun) credential(t *testing.T, principalID string) *webauthntest.Credential {
	t.Helper()

	cred, err := webauthntest.NewCredential([]byte(principalID), false)
	if err != nil {
		t.Fatalf("make the credential: %v", err)
	}

	return cred
}

// lostGrant runs the row of a provider that works: steps 1, 2, 3, 7 and 8.
func (r *recoveryRun) lostGrant(t *testing.T) {
	t.Helper()

	r.enableFreshStep(t)
	r.temporaryAdministrator(t)

	b := newBrowser(t, r.env)
	person := b.signIn(t)
	id := r.principalOf(t, person.Subject)
	grant := pageStep("7", `"principal:<principal ID>"`).with("<principal ID>", id)

	r.passes(t, pageStep("7", ".principals[]"), id)
	r.fails(t, grant, "mfa.fresh-step-required")
	r.freshOff(t)
	r.passes(t, grant, `"role": "site-administrator"`)

	r.usualFresh(t)
	r.passes(t, pageStep("8", "diff"), "The fresh step is as before.")
	b.wantGrants(t)
	r.endTemporaryAdministrator(t)
	r.deletesFiles(t)
	b.wantGrants(t)
}

// wantGrants proves that the person of the session reads the grants of the
// installation.
func (b browser) wantGrants(t *testing.T) {
	t.Helper()

	if a := b.do(t, b.server, http.MethodGet, b.env.URL+"/api/server/grants", nil); a.status != http.StatusOK {
		t.Fatalf("read the grants as the person of the provider = %d, want 200: %s", a.status, a.body)
	}
}

// principalOf returns the principal ID of the person with the subject.
func (r *recoveryRun) principalOf(t *testing.T, subject string) string {
	t.Helper()

	all := callHostPrincipals(t.Context(), t, r.env, r.env.AdminToken()).Principals

	i := slices.IndexFunc(all, func(p e2eHostPrincipal) bool { return p.Subject == subject })
	if i < 0 {
		t.Fatalf("no principal has the subject %s", subject)
	}

	return all[i].ID
}

// brokenProvider runs the row of a broken provider in the flags of the server:
// steps 1 to 4 and 8. The administrator of the provider works again at the
// end.
func (r *recoveryRun) brokenProvider(t *testing.T) {
	t.Helper()

	person := newBrowser(t, r.env).signIn(t)

	status, answer, err := r.env.ServerAPIStatus(t.Context(), http.MethodPost, "/api/server/grants",
		`{"subject":"principal:`+r.principalOf(t, person.Subject)+`","role":"site-administrator"}`)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("grant the person of the provider = %d, %v: %s", status, err, answer)
	}

	r.enableFreshStep(t)
	r.temporaryAdministrator(t)

	var restore func()

	r.restart(t, func() {
		restore = r.env.DropSignInFlags(t)

		r.env.SetFreshAuthEnabled("false")
	})
	user := r.newUser(t)
	r.newAdministrator(t)

	r.restart(t, func() { restore(); r.env.SetFreshAuthEnabled("") })
	r.passes(t, pageStep("8", "diff"), "The fresh step is as before.")

	b := newBrowser(t, r.env)
	sess := b.signIn(t)
	b.wantGrants(t)

	if r.env.Store() == e2e.StoreSQLite {
		r.consoleCleanUp(t, b, sess, user)
	} else {
		r.passes(t, pageStep("8", deleteNewUser), "The new user is deleted.")
		r.endTemporaryAdministrator(t)
		r.deletesFiles(t)
	}

	b.wantGrants(t)
	r.refused(t, recoveryAdmin, "local-user.password-sign-in-off")
}

// consoleCleanUp is the end of step 8 when no credential of the shell works:
// the administrator of the provider deletes both accounts in the console, and
// the operator deletes the files.
func (r *recoveryRun) consoleCleanUp(t *testing.T, b browser, sess e2eSession, user localPerson) {
	t.Helper()

	r.checkAuditLog(t)

	for _, id := range []string{r.principalOf(t, "recovery-temp"), user.Principal} {
		a := b.do(t, b.server, http.MethodDelete, b.env.URL+"/api/server/principals/"+id,
			http.Header{"Origin": {b.env.URL}, "X-Dustpan-Csrf": {sess.CSRFToken}})
		if a.status != http.StatusNoContent {
			t.Fatalf("delete %s in the console = %d, want 204: %s", id, a.status, a.body)
		}
	}

	r.passes(t, pageStep("8", "temp-admin.header && touch"))
	r.deletesFiles(t)
}

// deletesFiles runs the last block of step 8.
func (r *recoveryRun) deletesFiles(t *testing.T) {
	t.Helper()

	r.passes(t, pageStep("8", "rm -r"))

	if _, err := os.Stat(r.private()); !os.IsNotExist(err) {
		t.Errorf("the private directory is still there: %v", err)
	}
}

// brokenStoredProvider runs the row of a broken provider that an administrator
// made with the API: step 3 disables it. No person of it is an administrator, so
// step 8 cannot enable it.
// The temporary administrator ends before the clean-up, so the session of the
// new user does it.
func (r *recoveryRun) brokenStoredProvider(t *testing.T) {
	t.Helper()

	status, answer, err := r.env.ServerAPIStatus(t.Context(), http.MethodPost, "/api/server/sign-in-providers",
		storedProviderBody("http://127.0.0.1:1"))
	if err != nil || status != http.StatusCreated {
		t.Fatalf("make the provider = %d, %v: %s", status, err, answer)
	}

	r.refused(t, "alice", "local-user.password-sign-in-off")
	r.temporaryAdministrator(t)

	user := r.newUser(t)

	// The operator forgot step 3. The code in the file stays valid.
	r.fails(t, pageStep("4", "new_password").types(e2ePassword, e2ePassword), "local-user.password-sign-in-off")
	r.passes(t, pageStep("3", ".providers[]"), `"id": "`+e2e.StoredSignInProvider+`"`)
	r.passes(t, pageStep("3", "enabled: false").with("<provider>", e2e.StoredSignInProvider), `"enabled": false`)
	r.newAdministrator(t)

	// No person of the provider is an administrator, so the provider would lock
	// out the new administrator.
	r.fails(t, pageStep("8", "enabled: true").with("<provider>", e2e.StoredSignInProvider),
		"access.last-site-administrator")
	r.endedCleanUp(t, user)
}

// call sends one request with the bootstrap admin token and returns the answer.
func (r *recoveryRun) call(t *testing.T, method, path, body string, want int) string {
	t.Helper()

	status, answer, err := r.env.ServerAPIStatus(t.Context(), method, path, body)
	if err != nil || status != want {
		t.Fatalf("%s %s = %d, %v: %s, want %d", method, path, status, err, answer, want)
	}

	return answer
}

// storedProviderPath is the route of the provider that the cases store.
const storedProviderPath = "/api/server/sign-in-providers/" + e2e.StoredSignInProvider

// storedAdministrator stores a provider and makes one of its people the only
// site administrator who can sign in. It returns the ID of the person.
func (r *recoveryRun) storedAdministrator(t *testing.T) string {
	t.Helper()

	body := strings.TrimSuffix(storedProviderBody("http://127.0.0.1:1"), "}")
	r.call(t, http.MethodPost, "/api/server/sign-in-providers", body+`,"enabled":false}`, http.StatusCreated)

	subject := e2e.StoredSignInProvider + ":erin"
	r.call(t, http.MethodPost, "/api/server/principals",
		`{"kind":"person","subject":"`+subject+`","displayName":"Erin Example"}`, http.StatusCreated)

	id := r.principalOf(t, subject)
	r.call(t, http.MethodPost, "/api/server/grants",
		`{"subject":"principal:`+id+`","role":"site-administrator"}`, http.StatusCreated)
	r.call(t, http.MethodPatch, storedProviderPath, `{"version":1,"enabled":true}`, http.StatusOK)

	return id
}

// disablesLastProvider runs the disable of step 3 with its warning.
func (r *recoveryRun) disablesLastProvider(t *testing.T) {
	t.Helper()

	r.passes(t, pageStep("3", "enabled: false").with("<provider>", e2e.StoredSignInProvider),
		`"enabled": false`, "no site administrator whose role has no end can sign in now")
}

// lastStoredProvider runs the row of a broken stored provider while its person
// is the last site administrator who can sign in. Only the temporary
// administrator can disable the provider: the bootstrap admin token cannot.
func (r *recoveryRun) lastStoredProvider(t *testing.T) {
	t.Helper()

	r.storedAdministrator(t)
	r.temporaryAdministrator(t)

	answer := r.call(t, http.MethodPatch, storedProviderPath, `{"version":2,"enabled":false}`, http.StatusConflict)
	if !strings.Contains(answer, "access.last-site-administrator") {
		t.Fatalf("disable with the bootstrap admin token = %s, want access.last-site-administrator", answer)
	}

	r.newUser(t)
	r.disablesLastProvider(t)
	r.newAdministrator(t)

	r.passes(t, pageStep("8", "enabled: true").with("<provider>", e2e.StoredSignInProvider), `"enabled": true`)
	r.refused(t, recoveryAdmin, "local-user.password-sign-in-off")
}

// hostileProvider runs the part "A provider in wrong hands" on a server in
// maintenance mode. The server stays in the mode until the provider and its
// person are off.
func (r *recoveryRun) hostileProvider(t *testing.T) {
	t.Helper()

	id := r.storedAdministrator(t)
	r.call(t, http.MethodPost, "/api/dustpan/v1/maintenance/enter", "", http.StatusOK)

	r.temporaryAdministrator(t)
	r.disablesLastProvider(t)
	r.disablesPerson(t, id)
	r.passes(t, pageStep("3", "maintenance/leave"), `"state": "normal"`)
	r.recoversFromHostile(t)
}

// hostileProviderWithNoPassword is hostileProvider while the password sign-in
// is off. The server refuses the disable of the last provider, and maintenance
// mode refuses the change of the setting, so the server leaves the mode first.
func (r *recoveryRun) hostileProviderWithNoPassword(t *testing.T) {
	t.Helper()

	id := r.storedAdministrator(t)
	r.setPasswordSignInOff(t)
	r.call(t, http.MethodPost, "/api/dustpan/v1/maintenance/enter", "", http.StatusOK)

	r.temporaryAdministrator(t)

	disable := pageStep("3", "enabled: false").with("<provider>", e2e.StoredSignInProvider)

	r.fails(t, disable, "local-user.no-sign-in-path")
	r.fails(t, pageStep("3", "REVISION="), "maintenance.in-maintenance")
	r.passes(t, pageStep("3", "maintenance/leave"), `"state": "normal"`)
	r.passes(t, pageStep("3", "REVISION="), `"value": "true"`)
	r.disablesLastProvider(t)
	r.disablesPerson(t, id)
	r.recoversFromHostile(t)
}

// setPasswordSignInOff sets the password sign-in to "false".
func (r *recoveryRun) setPasswordSignInOff(t *testing.T) {
	t.Helper()

	_, tag := passkeysReadFreshAuth(t, r.env)

	resp, err := r.env.ServerAPIStatusKeyed(t.Context(), e2e.TypedRequest{
		Token: r.env.AdminToken(), Method: http.MethodPatch, Path: installSettingsRoute,
		ContentType: "application/merge-patch+json", Body: `{"signIn.localPassword.enabled":"false"}`, IfMatch: tag,
	}, e2e.NewIdempotencyKey())
	if err != nil || resp.Status != http.StatusOK {
		t.Fatalf("turn the password sign-in off = %d, %v: %s", resp.Status, err, resp.Body)
	}
}

// disablesPerson lists the people of the provider and disables the person.
func (r *recoveryRun) disablesPerson(t *testing.T, id string) {
	t.Helper()

	r.passes(t, pageStep("3", "?prefix=<provider>:").with("<provider>", e2e.StoredSignInProvider),
		`"id": "`+id+`"`, `"disabledAt": null`)
	r.passes(t, pageStep("3", "/disable").with("<principal ID>", id), `"disabledAt": "20`)
}

// recoversFromHostile makes the new administrator, and proves that nobody can
// enable the provider while its person is off.
func (r *recoveryRun) recoversFromHostile(t *testing.T) {
	t.Helper()

	r.newUser(t)
	r.newAdministrator(t)
	r.checkAuditLog(t)

	// The person is off, so nobody of the provider can sign in, and the
	// provider would lock the new administrator out.
	r.fails(t, pageStep("8", "enabled: true").with("<provider>", e2e.StoredSignInProvider),
		"access.last-site-administrator")
}

// endedCleanUp is the end of step 8 after the temporary administrator ended:
// the session of the new user deletes the temporary administrator first and
// its own account last. The new user is the only site administrator, so the
// server refuses the last deletion until another person has the role.
func (r *recoveryRun) endedCleanUp(t *testing.T, user localPerson) {
	t.Helper()

	r.checkAuditLog(t)

	// A disabled principal gets the answer of an ended one, with no wait for
	// the expiry.
	status, answer, err := r.env.ServerAPIStatus(t.Context(), http.MethodPost,
		"/api/server/principals/"+r.principalOf(t, "recovery-temp")+"/disable", "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("end the temporary administrator = %d, %v: %s", status, err, answer)
	}

	r.fails(t, pageStep("8", "pageSize=200"), "curl: (22) The requested URL returned error: 401")

	// A person can keep the new user by mistake. The later deletion takes the
	// mark back.
	r.passes(t, pageStep("8", "The new user stays."), "The new user stays.")

	// The wrong order must not delete the account of the session.
	r.fails(t, pageStep("8", deleteNewUser).afterEnd(), "Delete the temporary administrator first.")

	log := r.passes(t, pageStep("8", "pageSize=200").afterEnd())
	if !strings.Contains(log, "\t@host\tserver:manage-principals\t") {
		t.Fatalf("the audit log does not show the host command:\n%s", log)
	}

	r.passes(t, pageStep("8", "TEMP_ADMIN=").afterEnd(), "The temporary administrator is deleted.")

	// Nobody else is an administrator: the files and the account stay, also
	// when a person sends each block in the order of the page.
	r.fails(t, pageStep("8", deleteNewUser).afterEnd(), "access.last-site-administrator")
	r.fails(t, pageStep("8", "The new user stays."), "You sent the deletion of the new user")
	r.fails(t, pageStep("8", "rm -r"), "The new user of step 4 still exists.")

	next := signInAlice(t, localClient{env: r.env, browser: r.env.BrowserClient(t)}).principal
	r.passes(t, pageStep("7", `"principal:<principal ID>"`).with("<principal ID>", next).afterEnd(),
		`"role": "site-administrator"`)
	r.passes(t, pageStep("8", deleteNewUser).afterEnd(), "The new user is deleted.")
	r.deletesFiles(t)

	if slices.ContainsFunc(callHostPrincipals(t.Context(), t, r.env, r.env.AdminToken()).Principals,
		func(p e2eHostPrincipal) bool { return p.ID == user.Principal || p.Subject == "recovery-temp" }) {
		t.Fatal("an account of the recovery is still there")
	}
}
