//go:build e2e

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/webauthntest"
)

const recoveryPage = "docs/guides/nobody-can-sign-in.md"

// TestNobodyCanSignInGuide runs the shell blocks of the guide "Nobody can sign
// in" as they stand on the page, for each row of its first table, on each
// store. The test plays the operator: it stops and starts the server where the
// page says so, and it types the passwords.
func TestNobodyCanSignInGuide(t *testing.T) {
	t.Parallel()

	needRecoveryTools(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	page := readRecoveryPage(t)

	for _, db := range databases {
		for _, row := range recoveryRows() {
			t.Run(string(db)+"/"+row.name, func(t *testing.T) {
				t.Parallel()

				if db == e2e.StorePostgres && e2e.PostgresURL() == "" {
					t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
				}

				env := row.env(t.Context(), t, db)
				if env.HAEnabled() {
					t.Skip("the run restarts one server with other options")
				}

				row.run(&recoveryRun{env: env, page: page, work: t.TempDir(), fresh: row.fresh}, t)
			})
		}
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

// recoveryRow is one row of the first table of the page. fresh tells that the
// fresh step is on before the recovery.
type recoveryRow struct {
	env   func(ctx context.Context, tb testing.TB, store e2e.Store) *e2e.Env
	run   func(r *recoveryRun, t *testing.T)
	name  string
	fresh bool
}

// recoveryRows returns the rows of the first table of the page. A broken
// provider has one row on the page and three here: two values of the fresh
// step, and a provider that an administrator made with the API.
func recoveryRows() []recoveryRow {
	local, sso := e2e.NewRecoveryEnv, e2e.NewRecoveryEnvWithSignIn

	return []recoveryRow{
		{name: "password lost, fresh step off", fresh: false, env: local, run: (*recoveryRun).lostPassword},
		{name: "password lost, fresh step on", fresh: true, env: local, run: (*recoveryRun).lostPassword},
		{name: "passkey lost, fresh step off", fresh: false, env: local, run: (*recoveryRun).lostPasskey},
		{name: "passkey lost, fresh step on", fresh: true, env: local, run: (*recoveryRun).lostPasskey},
		{name: "provider works, fresh step off", fresh: false, env: sso, run: (*recoveryRun).lostGrant},
		{name: "provider works, fresh step on", fresh: true, env: sso, run: (*recoveryRun).lostGrant},
		{name: "provider broken, fresh step off", fresh: false, env: sso, run: (*recoveryRun).brokenProvider},
		{name: "provider broken, fresh step on", fresh: true, env: sso, run: (*recoveryRun).brokenProvider},
		{name: "stored provider broken", fresh: false, env: local, run: (*recoveryRun).brokenStoredProvider},
	}
}

// recoveryRun is one run of the guide: the server, the blocks of the page by
// section, the directory of the shell, and whether the fresh step is on before
// the recovery.
type recoveryRun struct {
	env   *e2e.Env
	page  map[string][]string
	work  string
	fresh bool
}

// recoveryStep names the blocks of one section to run, the values of the
// placeholders, and the lines that the operator types.
type recoveryStep struct {
	section string
	values  map[string]string
	typed   []string
	blocks  []int
}

// readRecoveryPage returns the shell blocks of the page. The key is the number
// of the section.
func readRecoveryPage(t *testing.T) map[string][]string {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(repoRoot(t), recoveryPage))
	if err != nil {
		t.Fatal(err)
	}

	heading := regexp.MustCompile(`^## (\d+)\. `)
	page := map[string][]string{}
	section, inBlock := "", false

	var block strings.Builder

	for line := range strings.Lines(string(raw)) {
		switch text := strings.TrimSuffix(line, "\n"); {
		case inBlock && text == "```":
			page[section] = append(page[section], block.String())
			inBlock = false

			block.Reset()
		case inBlock:
			block.WriteString(line)
		case text == "```sh":
			inBlock = true
		default:
			if m := heading.FindStringSubmatch(text); m != nil {
				section = m[1]
			}
		}
	}

	return page
}

// shell runs the blocks of s in a new shell, after the blocks of section 1,
// which only set the shell up. It returns the output.
func (r *recoveryRun) shell(t *testing.T, s *recoveryStep) string {
	t.Helper()

	var script strings.Builder

	script.WriteString("set -euo pipefail\n")

	for _, b := range r.page["1"] {
		script.WriteString(strings.ReplaceAll(b, "https://dustpan.example", r.env.URL))
	}

	for _, i := range s.blocks {
		if i >= len(r.page[s.section]) {
			t.Fatalf("section %s has %d blocks, want block %d", s.section, len(r.page[s.section]), i)
		}

		b := r.page[s.section][i]
		for name, value := range s.values {
			b = strings.ReplaceAll(b, name, value)
		}

		script.WriteString(b)
	}

	// The passkey routes need a public URL with the host name localhost, and the
	// certificate of the test proxy names only its address. So curl uses the
	// address, and the Origin header has the public URL.
	text := script.String()
	if !r.env.HasSignIn() {
		text = strings.ReplaceAll(text, "Origin: $DUSTPAN_URL", "Origin: "+r.env.PasskeyOrigin(t))
	}

	if err := os.WriteFile(filepath.Join(r.work, "step.sh"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	bin := filepath.Dir(r.env.ServerBinary(t))

	run := exec.CommandContext(t.Context(), "bash", "step.sh")
	run.Dir = r.work
	run.Stdin = strings.NewReader(strings.Join(s.typed, "\n") + "\n")
	run.Env = []string{
		"PATH=" + bin + ":" + os.Getenv("PATH"),
		"HOME=" + r.work,
		"CURL_CA_BUNDLE=" + r.env.CABundle(),
		"DUSTPAN_DATABASE=" + r.env.DatabaseURL(t),
		"DUSTPAN_ALLOW_INSECURE_DATABASE=true",
	}

	var out, errOut bytes.Buffer

	run.Stdout, run.Stderr = &out, &errOut

	if err := run.Run(); err != nil {
		t.Fatalf("section %s, blocks %v: %v\n%s\n%s", s.section, s.blocks, err, out.String(), errOut.String())
	}

	return out.String()
}

// wantOutput fails unless the output of the step s holds want.
func (r *recoveryRun) wantOutput(t *testing.T, s *recoveryStep, want string) {
	t.Helper()

	if out := r.shell(t, s); !strings.Contains(out, want) {
		t.Fatalf("section %s, blocks %v: output = %s, want %s", s.section, s.blocks, out, want)
	}
}

const (
	// recoveryAdmin is the user name of the new administrator of step 4.
	recoveryAdmin = "recovery-admin"
	// deleteNewUser is the block of step 8 that deletes this administrator.
	deleteNewUser = 1
)

// temporaryAdministrator runs step 2, and step 3 when restart is not nil:
// restart changes the options of the next start.
func (r *recoveryRun) temporaryAdministrator(t *testing.T, restart func()) {
	t.Helper()

	// SQLite needs the stop for the command, PostgreSQL only for step 3.
	stop := r.env.Store() == e2e.StoreSQLite

	if stop {
		r.env.StopServer(t.Context(), t)
	}

	r.shell(t, &recoveryStep{section: "2", blocks: []int{0}, values: nil, typed: nil})

	if restart != nil && !stop {
		r.env.StopServer(t.Context(), t)
	}

	if restart != nil {
		restart()
	}

	if stop || restart != nil {
		r.env.StartServer(t.Context(), t)
	}

	r.wantOutput(t, &recoveryStep{section: "2", blocks: []int{1}, values: nil, typed: nil}, `"value": false`)
}

// newAdministrator runs step 4 and returns the new person.
func (r *recoveryRun) newAdministrator(t *testing.T) localPerson {
	t.Helper()

	r.wantOutput(t, &recoveryStep{section: "4", blocks: []int{0}, values: nil, typed: nil},
		`"role": "site-administrator"`)
	r.shell(t, &recoveryStep{section: "4", blocks: []int{1}, values: nil, typed: []string{e2ePassword}})
	r.shell(t, &recoveryStep{section: "4", blocks: []int{2}, values: nil, typed: []string{e2ePassword}})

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

// localPerson is the part of a new local user that the test reads.
type localPerson struct {
	Principal string `json:"principal"`
	Subject   string `json:"subject"`
}

// cleanUp runs step 8. restart puts the usual options back, and is nil when
// the run did no step 3. more names the blocks that only some rows need:
// deleteNewUser deletes the account of step 4.
func (r *recoveryRun) cleanUp(t *testing.T, restart func(), more ...int) {
	t.Helper()

	if restart != nil {
		r.env.StopServer(t.Context(), t)
		restart()
		r.env.StartServer(t.Context(), t)
	}

	r.wantOutput(t, &recoveryStep{section: "8", blocks: []int{0}, values: nil, typed: nil},
		`"value": `+strconv.FormatBool(r.fresh))

	r.shell(t, &recoveryStep{section: "8", blocks: more, values: nil, typed: nil})

	entries := r.shell(t, &recoveryStep{section: "8", blocks: []int{2}, values: nil, typed: nil})
	t.Logf("audit log of the run:\n%s", entries)

	for _, want := range []string{
		`@host\tserver:manage-principals\t`, `@host\tserver:manage-access\t`, `@host\tserver:manage-tokens\t`,
		`@host\tserver:manage-temporary-administrators\t`, `recovery-temp\tserver:manage-temporary-administrators\t`,
		`recovery-temp\tserver:manage-access\t`,
	} {
		if !regexp.MustCompile(`(?m)^20\d\d-\S+Z\t` + want).MatchString(entries) {
			t.Errorf("the audit log does not show an entry with a time and %s", want)
		}
	}

	token := r.temporaryToken(t)

	r.shell(t, &recoveryStep{section: "8", blocks: []int{3}, values: nil, typed: nil})

	status, _, err := r.env.ServerAPIStatusAs(t.Context(), token, http.MethodGet, "/api/server/grants", "")
	if err != nil || status != http.StatusUnauthorized {
		t.Errorf("the temporary administrator after the clean-up = %d, %v; want 401", status, err)
	}

	if _, err := os.Stat(filepath.Join(r.work, "dustpan-recovery")); !os.IsNotExist(err) {
		t.Errorf("the private directory is still there: %v", err)
	}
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

// restartOptions are the changes of the options of the server: open for step
// 3, and usual for step 8. Both are nil for a row with no step 3.
type restartOptions struct {
	open  func()
	usual func()
}

// freshOptions returns the changes that turn the fresh step off and that put
// the usual option back.
func (r *recoveryRun) freshOptions() restartOptions {
	if !r.fresh {
		return restartOptions{open: nil, usual: nil}
	}

	return restartOptions{
		open:  func() { r.env.SetFreshAuthEnabled("false") },
		usual: func() { r.env.SetFreshAuthEnabled("") },
	}
}

// lostPassword runs the rows of a lost password: steps 1, 2, 4, 5 and 8, and
// step 3 with the fresh step on.
func (r *recoveryRun) lostPassword(t *testing.T) {
	t.Helper()

	_, alice := r.firstAdministrator(t)
	r.enableFreshStep(t)

	options := r.freshOptions()

	r.temporaryAdministrator(t, options.open)
	r.newAdministrator(t)

	values := map[string]string{"<principal ID>": alice.principal, "<user name>": "alice"}

	r.wantOutput(t, &recoveryStep{section: "5", blocks: []int{0}, values: nil, typed: nil}, alice.principal)
	r.shell(t, &recoveryStep{section: "5", blocks: []int{1}, values: values, typed: nil})
	r.shell(t, &recoveryStep{section: "5", blocks: []int{2}, values: nil, typed: []string{e2eNewPassword}})
	r.shell(t, &recoveryStep{section: "5", blocks: []int{3}, values: values, typed: []string{e2eNewPassword}})

	r.cleanUp(t, options.usual, deleteNewUser)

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

// lostPasskey runs the rows of a lost passkey: steps 1, 2, 4, 6 and 8, and
// step 3 with the fresh step on. The new account then takes a new passkey.
func (r *recoveryRun) lostPasskey(t *testing.T) {
	t.Helper()

	c, alice := r.firstAdministrator(t)
	addPasskey(t, c, alice, webauthntest.New("localhost", r.env.PasskeyOrigin(t)), r.credential(t, alice.principal))

	r.enableFreshStep(t)

	// The password still signs in, and the person cannot add a new passkey.
	old, csrf := r.signsIn(t, "alice", e2ePassword, alice.subject)
	old.send(t, http.MethodPost, "/api/dustpan/v1/me/passkeys/register/begin", "", asBrowser(csrf)).
		want(t, "add a passkey to the old account", http.StatusForbidden, "mfa.fresh-step-required")

	options := r.freshOptions()

	r.temporaryAdministrator(t, options.open)
	person := r.newAdministrator(t)

	r.shell(t, &recoveryStep{
		section: "6", blocks: []int{0}, values: map[string]string{"<principal ID>": alice.principal}, typed: nil,
	})

	r.cleanUp(t, options.usual)
	r.refused(t, "alice", "local-user.sign-in-failed")

	next, csrf := r.signsIn(t, recoveryAdmin, e2ePassword, person.Subject)
	addPasskey(t, next, signedInPerson{principal: person.Principal, subject: person.Subject, csrf: csrf},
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

// lostGrant runs the rows of a provider that works: steps 1, 2, 7 and 8, and
// step 3 with the fresh step on.
func (r *recoveryRun) lostGrant(t *testing.T) {
	t.Helper()

	r.enableFreshStep(t)

	options := r.freshOptions()
	r.temporaryAdministrator(t, options.open)

	b := newBrowser(t, r.env)
	person := b.signIn(t)

	id := r.principalOf(t, person.Subject)

	r.wantOutput(t, &recoveryStep{section: "7", blocks: []int{0}, values: nil, typed: nil}, id)
	r.wantOutput(t, &recoveryStep{
		section: "7", blocks: []int{1}, values: map[string]string{"<principal ID>": id}, typed: nil,
	}, `"role": "site-administrator"`)

	r.cleanUp(t, options.usual)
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

	var restore func()

	r.temporaryAdministrator(t, func() {
		restore = r.env.DropSignInFlags(t)

		r.env.SetFreshAuthEnabled("false")
	})
	r.newAdministrator(t)

	r.cleanUp(t, func() { restore(); r.env.SetFreshAuthEnabled("") }, deleteNewUser)

	b := newBrowser(t, r.env)
	b.signIn(t)
	b.wantGrants(t)
	r.refused(t, recoveryAdmin, "local-user.password-sign-in-off")
}

// brokenStoredProvider runs the row of a broken provider that an administrator
// made with the API: the request of step 3 disables it.
func (r *recoveryRun) brokenStoredProvider(t *testing.T) {
	t.Helper()

	status, answer, err := r.env.ServerAPIStatus(t.Context(), http.MethodPost, "/api/server/sign-in-providers",
		storedProviderBody("http://127.0.0.1:1"))
	if err != nil || status != http.StatusCreated {
		t.Fatalf("make the provider = %d, %v: %s", status, err, answer)
	}

	r.refused(t, "alice", "local-user.password-sign-in-off")
	r.temporaryAdministrator(t, nil)
	r.wantOutput(t, &recoveryStep{section: "3", blocks: []int{0}, values: nil, typed: nil},
		`"id": "`+e2e.StoredSignInProvider+`"`)
	r.wantOutput(t, &recoveryStep{
		section: "3", blocks: []int{1}, values: map[string]string{"<provider>": e2e.StoredSignInProvider}, typed: nil,
	}, `"enabled": false`)

	person := r.newAdministrator(t)

	r.cleanUp(t, nil)
	r.signsIn(t, recoveryAdmin, e2ePassword, person.Subject)
}
