package cli_test

import (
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
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/setting"
)

// envPattern finds environment names in Go string literals: a DUSTPAN_
// setting the code reads, prints or sets. The word boundary keeps a name
// that only ends in DUSTPAN_ (the OPENDUSTPAN_ variables of the compose
// stack, which are not server settings) from counting as one.
var envPattern = regexp.MustCompile(`\bDUSTPAN_[A-Z0-9_]+`)

// TestEveryEnvVarHasADeclaration scans the Go sources for DUSTPAN_ names
// and proves each one has a setting declaration, so no setting is read
// without its flag, default and help in one place. Test-only names
// (DUSTPAN_TEST_*, DUSTPAN_BLOBTEST_*) are fixtures, not settings.
func TestEveryEnvVarHasADeclaration(t *testing.T) {
	t.Parallel()

	root := repoRoot(t)
	found := map[string]bool{}

	for _, dir := range []string{"cmd", "internal", "pkg", "e2e"} {
		collectEnvNames(t, filepath.Join(root, dir), found)
	}

	declared := map[string]bool{}
	for _, env := range cli.DeclaredEnvs() {
		declared[env] = true
	}

	var missing []string

	for name := range found {
		if strings.HasPrefix(name, "DUSTPAN_TEST_") || strings.HasPrefix(name, "DUSTPAN_BLOBTEST_") {
			continue
		}

		// DUSTPAN_DEV marks a shell that holds the dev credentials, and
		// DUSTPAN_LAUNCHER_RESTARTED marks the second start of the launcher. No
		// flag or key sets them, so they are markers and not settings.
		if name == "DUSTPAN_DEV" || name == "DUSTPAN_LAUNCHER_RESTARTED" {
			continue
		}

		// The operator chooses the end of the name of a variable with the bind
		// password of a stored LDAP provider, and lists the name in the setting
		// storedLDAP.passwordRefs. So no declaration can hold it.
		if strings.HasPrefix(name, "DUSTPAN_LDAP_PASSWORD_") {
			continue
		}

		if !declared[name] {
			missing = append(missing, name)
		}
	}

	slices.Sort(missing)

	if len(missing) > 0 {
		t.Fatalf("settings without a declaration: %s", strings.Join(missing, ", "))
	}
}

// collectEnvNames adds every DUSTPAN_ name in the string literals of the Go
// files under dir to found. Comments never add names: only literals reach
// the code that reads them.
func collectEnvNames(t *testing.T, dir string, found map[string]bool) {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}

	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())

		if entry.IsDir() {
			collectEnvNames(t, path, found)

			continue
		}

		if strings.HasSuffix(entry.Name(), ".go") {
			collectFileEnvNames(t, path, found)
		}
	}
}

// collectFileEnvNames adds every DUSTPAN_ name in the string literals of
// the Go file at path to found.
func collectFileEnvNames(t *testing.T, path string, found map[string]bool) {
	t.Helper()

	node, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}

	ast.Inspect(node, func(n ast.Node) bool {
		literal, ok := n.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return true
		}

		value, err := strconv.Unquote(literal.Value)
		if err != nil {
			return true
		}

		for _, name := range envPattern.FindAllString(value, -1) {
			found[name] = true
		}

		return true
	})
}

// urlWords find a URL in the text of a declaration, and secretWords find a
// secret or a credential.
var (
	urlWords    = regexp.MustCompile(`(?i)\burl\b|://`)
	secretWords = regexp.MustCompile(`(?i)token|secret|password|passphrase|credential|\bkeys?\b|\bheaders\b|\bdsn\b`)
)

// notSecretSettings names the settings that match secretWords and hold no
// secret, each with the reason. A new entry needs a real reason.
func notSecretSettings() map[string]string {
	return map[string]string{
		"allowed-origins":       "a list of console origins; the help names the CORS headers",
		"recovery-mode":         "a mode name; the help names the offline operator key",
		"tls.tls12Destinations": "a list of host:port destinations; the help names the exact keys, which hold no secret",
		"tls-cert":              "a path of a certificate file; the help names the key file",
		"tls-key":               "a path of a key file, not its content",
		"out":                   "a path of the new key file, not its content",
		"ldap.provider":         "a provider ID, which each subject shows; the help names the reserved IDs token and scim-token",
		"oidc-provider":         "a provider ID, which each subject shows; the help names the reserved IDs token and scim-token",
	}
}

// TestFilePathSettingsAreMarked proves that each setting that holds a file
// path, a directory path or the path of a secret file has the FilePath mark,
// and that no other setting has it. A path shows only set or not set in the
// log, the audit entry and the settings API.
func TestFilePathSettingsAreMarked(t *testing.T) {
	t.Parallel()

	want := map[string]bool{
		"config":                            true,
		"console-dir":                       true,
		"tls-cert":                          true,
		"tls-key":                           true,
		"blob-dir":                          true,
		"key-encryption-key-file":           true,
		"audit-signing-key-file":            true,
		"audit-verify-keys-file":            true,
		"ldap-ca-file":                      true,
		"admin-token-file":                  true,
		"out":                               true,
		"ca-file":                           true,
		"data-dir":                          true,
		"DUSTPAN_DATA_DIR":                  true,
		"DUSTPAN_OIDC_CLIENT_SECRET_FILE":   true,
		"DUSTPAN_LDAP_BIND_PASSWORD_FILE":   true,
		"DUSTPAN_AUDIT_WEBHOOK_SECRET_FILE": true,
		"DUSTPAN_LOG_WEBHOOK_SECRET_FILE":   true,
		"DUSTPAN_AUDIT_OTLP_HEADERS_FILE":   true,
		"DUSTPAN_LOG_OTLP_HEADERS_FILE":     true,
	}

	settings := append(slices.Clone(cli.Settings), cli.DevFlags()...)
	for _, s := range settings {
		key := s.Name()
		if s.Flag != "" {
			key = s.Flag
		}

		if s.FilePath != want[key] {
			t.Errorf("setting %s: FilePath = %v, want %v", key, s.FilePath, want[key])
		}
		if s.FilePath && s.Kind != cli.KindString {
			t.Errorf("setting %s: a path must be a string", key)
		}
	}
}

// TestSensitiveSettingsAreMarked is the guard of ADR 63 decision 6. It
// checks each string declaration, so it also checks the settings that later
// changes add:
//
//   - A setting that holds a URL is sensitive, or it refuses a URL with user
//     information (the URL mark), so a log line can show its value.
//   - A setting that holds a secret or a credential is sensitive. Its flag,
//     its variable, its help or its reference names one, or it is a variable
//     with no flag: a value that no flag takes is a secret by design.
//
// A path (a name that ends in -file, _FILE or _DIR), a bool and an int hold
// no secret.
func TestSensitiveSettingsAreMarked(t *testing.T) {
	t.Parallel()

	for _, s := range cli.Settings {
		if s.StepInput || s.Kind != cli.KindString {
			continue
		}

		text := s.Flag + " " + s.Env + " " + s.Help + " " + s.Reference

		if urlWords.MatchString(text) && !s.Sensitive && !s.URL {
			t.Errorf("setting %s holds a URL, and it is not sensitive and does not refuse user information", s.Name())
		}

		holdsSecret := !holdsPath(s) && (secretWords.MatchString(text) || s.Flag == "")

		if _, ok := notSecretSettings()[s.Name()]; ok {
			continue
		}

		if holdsSecret && !s.Sensitive {
			t.Errorf("setting %s holds a secret or a credential and has no sensitive mark", s.Name())
		}
	}
}

// holdsPath reports whether a setting names a file or a directory: its flag
// ends in -file, or its variable ends in _FILE or _DIR.
func holdsPath(s *cli.Setting) bool {
	return strings.HasSuffix(s.Flag, "-file") || strings.HasSuffix(s.Env, "_FILE") || strings.HasSuffix(s.Env, "_DIR")
}

// TestStepInputsAreNotSettings proves a variable that the launcher sets for a
// step has no flag, no file key and no secret mark: the server does not read
// it, and it holds no credential. The sensitive-mark test skips these
// declarations, so this test keeps the skip narrow.
func TestStepInputsAreNotSettings(t *testing.T) {
	t.Parallel()

	for _, s := range cli.Settings {
		if !s.StepInput {
			continue
		}

		if s.Flag != "" || s.File != "" || s.Sensitive {
			t.Errorf("step variable %s has a flag, a file key or a sensitive mark", s.Name())
		}

		if job.IsCredentialEnv(s.Env) || secretWords.MatchString(s.Env+" "+s.Doc) {
			t.Errorf(
				"step variable %s matches a credential rule: a step never gets a credential through a variable",
				s.Name(),
			)
		}
	}
}

// TestStepInputsMatchTheLauncher proves the step declarations and the
// variables that the launcher sets are the same set.
func TestStepInputsMatchTheLauncher(t *testing.T) {
	t.Parallel()

	want := []string{
		launcher.EnvJob, launcher.EnvPhase, launcher.EnvStep, launcher.EnvUnit,
		launcher.EnvNamespace, launcher.EnvCommit, launcher.EnvServer, launcher.EnvSweepReport,
		launcher.EnvHelperSocket,
	}

	var got []string

	for _, s := range cli.Settings {
		if s.StepInput {
			got = append(got, s.Env)
		}
	}

	slices.Sort(got)
	slices.Sort(want)

	if !slices.Equal(got, want) {
		t.Errorf("step variables = %v, want %v", got, want)
	}
}

// TestFileKeysAreServed proves each declaration with a file key is a serve
// setting, or is the admin token file. A declaration that serve does not
// register must not open a file key: the file would hold a value that no
// code reads.
func TestFileKeysAreServed(t *testing.T) {
	t.Parallel()

	served := map[string]bool{}
	for _, s := range cli.ServeSettings() {
		served[s.Name()] = true
	}

	for _, s := range cli.Settings {
		if s.File != "" && !served[s.Name()] && s.Env != "DUSTPAN_ADMIN_TOKEN_FILE" {
			t.Errorf("setting %s has a file key and serve does not register it", s.Name())
		}
	}
}

// TestLDAPSubjectFailureLimitDeclaration proves the lockout setting has one
// declaration with the flag, the variable, the file key and the default of
// the lockout, and that the settings resource declares it.
func TestLDAPSubjectFailureLimitDeclaration(t *testing.T) {
	t.Parallel()

	s := cli.ByFlag("ldap-subject-failure-limit")
	if s == nil || s.Kind != cli.KindInt || s.Env != "DUSTPAN_LDAP_SUBJECT_FAILURE_LIMIT" ||
		s.File != "ldap.subjectFailureLimit" || s.Default != strconv.Itoa(authgate.DefaultSubjectFailureLimit) {
		t.Fatalf("declaration = %+v, want the lockout setting with its default", s)
	}

	if byFile := cli.ByFile("ldap.subjectFailureLimit"); byFile != s {
		t.Fatalf("ByFile = %+v, want the setting of the flag", byFile)
	}

	found := false

	for _, d := range cli.SettingDeclarations() {
		if d.Key != s.File {
			continue
		}

		found = true

		if d.Default != s.Default || d.Kind != setting.KindInt {
			t.Fatalf("settings resource declaration = %+v, want the default and the kind of the flag", d)
		}
	}

	if !found {
		t.Fatalf("the settings resource does not declare %s", s.File)
	}
}

// TestRetentionDeclarationsMatchHistory proves the retention default equals
// the history default.
func TestRetentionDeclarationsMatchHistory(t *testing.T) {
	t.Parallel()

	for _, flag := range []string{history.PlanRetentionFlag, history.JobLogRetentionFlag} {
		var found bool

		for _, s := range cli.Settings {
			if s.Flag != flag {
				continue
			}

			found = true

			d, err := time.ParseDuration(s.Default)
			if err != nil || d != history.DefaultRetention {
				t.Errorf("setting %s default = %q, want %s", flag, s.Default, history.DefaultRetention)
			}
		}

		if !found {
			t.Errorf("no declaration for %s", flag)
		}
	}
}

// checkRefusesUserInfo proves s.CheckURL refuses each URL with user
// information, and that the error names the setting, never the password.
func checkRefusesUserInfo(t *testing.T, s *cli.Setting, password string) {
	t.Helper()

	for _, value := range []string{
		"https://user:" + password + "@dustpan.example",
		"s3://user:" + password + "@bucket/prefix",
		"http://" + password + "@[::1",
	} {
		err := s.CheckURL(cli.SourceFlag, value)
		if err == nil {
			t.Errorf("%s.CheckURL refused nothing", s.Name())

			continue
		}

		if !errors.Is(err, cli.ErrURLUserInfo) && !errors.Is(err, cli.ErrURLInvalid) {
			t.Errorf("%s.CheckURL = %v, want a URL error", s.Name(), err)
		}

		if strings.Contains(err.Error(), password) || !strings.Contains(err.Error(), s.Label()) {
			t.Errorf("%s.CheckURL error %q holds the value or does not name the setting", s.Name(), err)
		}
	}
}

// TestURLSettingsRefuseUserInfo proves CheckURL refuses user information in
// each URL setting, and that the error names the setting, never the value.
func TestURLSettingsRefuseUserInfo(t *testing.T) {
	t.Parallel()

	for _, s := range cli.Settings {
		if !s.URL {
			continue
		}

		checkRefusesUserInfo(t, s, "pw-"+canaryValue)

		for _, value := range []string{"", "https://dustpan.example", "s3://bucket/prefix", "fs", "dir:/var/backups"} {
			if err := s.CheckURL(cli.SourceFlag, value); err != nil {
				t.Errorf("%s.CheckURL(%q) = %v, want nil", s.Name(), value, err)
			}
		}
	}
}

// TestURLSettingsRefuseQueryAndFragment proves CheckURL refuses a query or a
// fragment in every URL setting, including a URL with no host, and keeps the
// ? and # of a dir:<path> value.
func TestURLSettingsRefuseQueryAndFragment(t *testing.T) {
	t.Parallel()

	for _, s := range cli.Settings {
		if !s.URL {
			continue
		}

		for _, value := range []string{
			"https://host.example?token=" + canaryValue,
			"https://host.example#" + canaryValue,
			"https:///?token=" + canaryValue,
			"s3:///bucket?x=" + canaryValue,
			"s3:?" + canaryValue,
		} {
			err := s.CheckURL(cli.SourceFlag, value)
			if err == nil || !errors.Is(err, cli.ErrURLQuery) {
				t.Errorf("%s.CheckURL(%q) = %v, want ErrURLQuery", s.Name(), value, err)

				continue
			}

			if strings.Contains(err.Error(), canaryValue) || !strings.Contains(err.Error(), s.Label()) {
				t.Errorf("%s.CheckURL error %q holds the value or does not name the setting", s.Name(), err)
			}
		}

		if err := s.CheckURL(cli.SourceFlag, "dir:/var/backups/odd?name#"+canaryValue); err != nil {
			t.Errorf("%s.CheckURL refuses a dir path with ? and #: %v", s.Name(), err)
		}
	}
}

// TestSecretsHaveNoFlag proves a secret never comes from a flag (ADR 63
// decision 4): a sensitive setting with no URL in its declaration has no
// flag and no file key. The database URL and the other URLs keep the flags
// that they had before ADR 63.
func TestSecretsHaveNoFlag(t *testing.T) {
	t.Parallel()

	url := regexp.MustCompile(`(?i)\burl\b|://`)

	for _, s := range cli.Settings {
		if !s.Sensitive || url.MatchString(s.Help+" "+s.Reference) {
			continue
		}

		if s.Flag != "" || s.File != "" {
			t.Errorf("secret %s has a flag or a file key", s.Name())
		}
	}
}

// TestFileKeysAreUnique proves no two declarations share a file key, and
// that each serve flag has one.
func TestFileKeysAreUnique(t *testing.T) {
	t.Parallel()

	seen := map[string]bool{}

	for _, s := range cli.Settings {
		if s.File == "" {
			continue
		}

		if seen[s.File] {
			t.Errorf("file key %s is declared twice", s.File)
		}

		seen[s.File] = true
	}

	for _, s := range cli.ServeFlags() {
		// The setting that lets a production installation restore a dev backup
		// has no file key and no variable on purpose: only the flag sets it.
		if s.File == "" && s.Flag != "config" && s.Flag != cli.UnsafeAllowDevBackupsFlag {
			t.Errorf("serve flag --%s has no file key", s.Flag)
		}
	}
}

// TestMaxPluginSpoolsDeclaration proves the bound of the plugin download
// spools has one declaration with the flag, the variable, the file key and the
// default 8 (the effective value), that dev takes it, and that the api component reads it. The start
// check of the binary refuses a negative value; TestServeRefusesNegativePluginSpools
// in cmd/opendustpan proves that refusal, because this package holds no value check.
func TestMaxPluginSpoolsDeclaration(t *testing.T) {
	t.Parallel()

	s := cli.ByFlag("max-plugin-spools")
	if s == nil || s.Kind != cli.KindInt || s.Env != "DUSTPAN_MAX_PLUGIN_SPOOLS" || s.File != "max-plugin-spools" ||
		s.Default != "8" {
		t.Fatalf("declaration = %+v, want the spool bound with the effective default 8", s)
	}

	if !strings.Contains(s.Reference, "`8` plugin downloads") || !strings.Contains(s.Reference, "503") {
		t.Fatalf("reference = %q, want the effective default and the 503 of a download over the bound", s.Reference)
	}

	if dev := cli.DevByFlag("max-plugin-spools"); dev == nil || dev.Default != s.Default {
		t.Fatalf("dev declaration = %+v, want the serve declaration", dev)
	}

	if got := cli.ComponentOnly("max-plugin-spools"); got != cli.ComponentAPI {
		t.Fatalf("component = %q, want %q", got, cli.ComponentAPI)
	}
}

// TestMaxPluginSpoolsInTheSettingsAPI proves that the settings resource
// declares the spool bound with the effective default 8, the kind int, and a text that
// names the effective value 8 and the refusal of a negative value.
func TestMaxPluginSpoolsInTheSettingsAPI(t *testing.T) {
	t.Parallel()

	found := false

	for _, d := range cli.SettingDeclarations() {
		if d.Key != "max-plugin-spools" {
			continue
		}

		found = true

		if d.Default != "8" || d.Kind != setting.KindInt || !strings.Contains(d.Doc, "8 plugin downloads") ||
			!strings.Contains(d.Doc, "negative value stops the start") {
			t.Fatalf("settings resource declaration = %+v, want the effective default 8", d)
		}
	}

	if !found {
		t.Fatal("the settings resource does not declare max-plugin-spools")
	}
}

// TestRetentionSettingsAreInTheSettingsAPI proves that the settings resource
// declares both retention settings with the history default, so the API shows
// the effective value.
func TestRetentionSettingsAreInTheSettingsAPI(t *testing.T) {
	t.Parallel()

	declared := map[string]string{}
	for _, d := range cli.SettingDeclarations() {
		declared[d.Key] = d.Default
	}

	for _, key := range []string{history.PlanRetentionFlag, history.JobLogRetentionFlag} {
		def, ok := declared[key]
		if !ok {
			t.Errorf("settings resource does not declare %s", key)

			continue
		}

		if d, err := time.ParseDuration(def); err != nil || d != history.DefaultRetention {
			t.Errorf("settings resource default of %s = %q, want %s", key, def, history.DefaultRetention)
		}
	}
}
