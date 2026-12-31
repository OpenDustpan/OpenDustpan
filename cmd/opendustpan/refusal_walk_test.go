package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/fakecred"
)

// badText is a value that no setting with a form accepts: it has a space, a
// character outside ASCII and an exclamation mark.
const badText = usageCanary + " \u00e9!"

// settingClass says what a server does with a wrong value of a setting. The
// declaration of a setting says whether it accepts every text (FreeText). A new
// setting has neither, so the walk fails for it until the start refuses the
// value, or until a person writes the reason in the declaration.
type settingClass struct {
	// later names the check that refuses a wrong value after the log of the
	// settings, so the test lets the start continue.
	later string
	// reload says why a reload accepts a value that the start refuses.
	reload string
	// refuses says why the start refuses badText for a setting whose
	// declaration accepts a value of any form.
	refuses string
}

const (
	filesAtStart = "a reload does not open the file, because the operator can remove it after the start. " +
		"The value applies at the next start, which opens the file"
	dirAtStart   = "a reload does not open the directory. The value applies at the next start, which opens it"
	headerText   = "a header holds only printable ASCII"
	sinksAtStart = "the value is sensitive, so each log line shows only set. The next start opens the sink"
)

// settingClasses holds each serve setting that is not refused both at the
// start and at a reload.
func settingClasses() map[string]settingClass {
	return map[string]settingClass{
		"audit-sink": {later: "the start opens the audit sinks after the store", reload: sinksAtStart, refuses: ""},
		"log-sink":   {later: "", reload: sinksAtStart, refuses: ""},

		"key-encryption-key-file":  {later: "", reload: filesAtStart, refuses: ""},
		"audit-signing-key-file":   {later: "", reload: filesAtStart, refuses: ""},
		"audit-verify-keys-file":   {later: "", reload: filesAtStart, refuses: ""},
		"tls-cert":                 {later: "", reload: filesAtStart, refuses: ""},
		"tls-key":                  {later: "", reload: filesAtStart, refuses: ""},
		"DUSTPAN_ADMIN_TOKEN_FILE": {later: "", reload: filesAtStart, refuses: ""},
		"console-dir":              {later: "", reload: dirAtStart, refuses: ""},

		"console-content-type-options": {later: "", reload: "", refuses: headerText},
		"console-frame-options":        {later: "", reload: "", refuses: headerText},
		"console-csp":                  {later: "", reload: "", refuses: headerText},
		"console-hsts":                 {later: "", reload: "", refuses: headerText},
	}
}

// startAccepts reports whether the start accepts the wrong values of s: its
// declaration says so, and no rule of the setting refuses them.
func startAccepts(s *cli.Setting) bool {
	return (s.FreeText != "" || s.UnknownForm != "") && settingClasses()[settingID(s)].refuses == ""
}

// settingID is the name of s in settingClasses: the flag, or the variable of a
// setting that has no flag.
func settingID(s *cli.Setting) string {
	if s.Flag != "" {
		return s.Flag
	}

	return s.Env
}

// badValues answers the wrong values of s. Each holds the canary. The walks
// name a subtest by the position of its value: a temporary directory has the
// name of the subtest, and the log shows the paths in it.
func badValues(s *cli.Setting) []string {
	out := []string{badText}

	if s.URL {
		out = append(
			out,
			fakecred.URL("https", "app", usageCanary, "host.example", ""),
			"https://host.example/?token="+usageCanary,
			"https://host.example/#"+usageCanary,
			"https://%zz"+usageCanary,
		)
	}

	switch settingID(s) {
	case "database":
		out = append(
			out,
			rawDatabaseURL("x@"+usageCanary),
			rawDatabaseURL(usageCanary+"@x"),
			rawDatabaseURL("12/"+usageCanary),
			rawDatabaseURL("12?"+usageCanary),
			rawDatabaseURL("12#"+usageCanary),
			"postgres://db.example:"+usageCanary+"/app",
			"postgres://db.example/app?sslmode="+usageCanary,
			"mysql://"+usageCanary,
			"sqlite:"+rawDatabaseURL(usageCanary),
			"sqlite:/none/"+usageCanary+"/dustpan.db",
			"sqlite:/dev/null/"+usageCanary,
			"postgres://db.example/app?application_name=a;b="+usageCanary,
			// The host is a local address: a check that is lost must not send
			// the value to a real host.
			"postgres://app&password="+usageCanary+"@127.0.0.1:1/app?sslmode=disable",
			"postgres://app;password="+usageCanary+"@127.0.0.1:1/app?sslmode=disable",
			"postgres://password="+usageCanary+"@127.0.0.1:1/app?sslmode=disable",
			"postgres://user=app;password="+usageCanary+"@127.0.0.1:1/app?sslmode=disable",
			"postgres://app@127.0.0.1&password="+usageCanary+"/app?sslmode=disable",
			"postgres://app@127.0.0.1;password="+usageCanary+"/app?sslmode=disable",
			"postgres://host=127.0.0.1&password="+usageCanary+"/app?sslmode=disable",
			"postgres://user=app,password="+usageCanary+",host=127.0.0.1/app?sslmode=disable",
			"postgres://app@127.0.0.1:1/app&password="+usageCanary+"?sslmode=disable",
			"postgres://app@127.0.0.1:1/app;password="+usageCanary+"?sslmode=disable",
			"postgres://app@127.0.0.1:1/app&sslmode=disable&password="+usageCanary,
			"postgres://app@127.0.0.1:1/app%3Fpassword="+usageCanary+"?sslmode=disable",
			"postgres://app@127.0.0.1:1/app?sslmode=disable?password="+usageCanary,
			"postgres://app@127.0.0.1:1/app??password="+usageCanary+"&sslmode=disable",
			"postgres://"+usageCanary+"!/app?sslmode=disable",
		)
	case "listen":
		out = append(out, usageCanary+":1:2", ":99999"+usageCanary, "["+usageCanary, "pass "+usageCanary+":8080")
	case "audit-sink", "log-sink":
		out = badSinks()
	case "allowed-origins":
		out = append(out, "https://a.example,https://"+usageCanary+"/x")
	case "trusted-proxies",
		"git-host-allowed-ranges",
		"cas-allowed-ranges",
		"audit-sink-allowed-ranges",
		"ldap-allowed-ranges":
		out = append(out, "10.0.0.0/8,"+usageCanary)
	case "tls12-destinations":
		out = append(out, "a.example:636,*."+usageCanary+":636")
	case "out":
		out = []string{"/" + usageCanary + "/none/x.key"}
	default:
	}

	return out
}

// rawDatabaseURL answers a database URL that holds password with no encoding.
func rawDatabaseURL(password string) string {
	const placeholder = "placeholder"

	return strings.Replace(fakecred.URL("postgres", "app", placeholder, "db.example", "app"), placeholder, password, 1)
}

// badSinks answers the wrong values of a sink setting, one for each kind.
func badSinks() []string {
	return []string{
		usageCanary,
		usageCanary + ":x",
		"file:/" + usageCanary + "/none/x.log",
		"webhook:http://" + usageCanary,
		"webhook:https://127.0.0.1/" + usageCanary,
		"otlp:https://127.0.0.1/" + usageCanary,
		"syslog+tcp://" + usageCanary,
		"syslog+tcp://host.example:514?facility=" + usageCanary,
		"syslog+tcp://host.example:514?max-size=" + usageCanary,
		"syslog+tls://host.example:514?ca-file=" + usageCanary,
		"syslog+tcp://%zz" + usageCanary,
		"blob:../" + usageCanary,
		"blob:namespaces/" + usageCanary,
	}
}

// companions answers the other settings that serve needs before it reads s, by
// flag.
func companions(t *testing.T, s *cli.Setting) map[string]string {
	t.Helper()

	dir := t.TempDir()

	key := filepath.Join(dir, "dustpan.key")
	if err := os.WriteFile(key, []byte(testKeyBase64()+"\n"), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}

	out := map[string]string{
		"database": "sqlite:" + filepath.Join(dir, "dustpan.db"), "listen": "127.0.0.1:0",
		"key-encryption-key-file": key,
	}

	id := settingID(s)

	switch {
	case strings.HasPrefix(id, "ldap-"):
		maps.Copy(out, ldapCompanions(id))
	case strings.HasPrefix(id, "oidc-"):
		out["oidc-issuer"] = "https://id.example"
		out["oidc-provider"] = "corp"
		out["oidc-client-id"] = "app"
	case id == "database":
		// Without it, the refusal of the transport hides a check that is lost.
		out["allow-insecure-database"] = "true"
	case id == "tls-cert" || id == "tls-key":
		file := certFile(t)
		out["tls-cert"], out["tls-key"] = file, file
	case id == "audit-signing-key-file" || id == "audit-verify-keys-file":
		out["audit-checkpoints"] = "true"
		out["audit-signing-key-file"] = key
	default:
	}

	delete(out, s.Flag)

	return out
}

// ldapCompanions answers the LDAP settings that make the start read the LDAP
// setting id.
func ldapCompanions(id string) map[string]string {
	out := map[string]string{
		"ldap-url": "ldaps://ldap.example", "ldap-provider": "corp",
		"ldap-bind-dn": "cn=reader,dc=example", "ldap-base-dn": "dc=example",
		"ldap-user-filter": "(uid={user})", "ldap-user-name-attribute": "uid",
	}

	switch {
	case id == "ldap-group-member-of-attribute":
		out["ldap-groups"] = "memberOf"
		out["ldap-group-base-dn"] = "dc=example"
		out["ldap-group-name-attribute"] = "cn"
	case strings.HasPrefix(id, "ldap-group-"):
		out["ldap-groups"] = "search"
		out["ldap-group-base-dn"] = "dc=example"
		out["ldap-group-filter"] = "(objectClass=groupOfNames)"
		out["ldap-group-member-attribute"] = "member"
		out["ldap-group-name-attribute"] = "cn"
	case id == "ldap-disabled-attribute":
		out["ldap-disabled-mask"] = "2"
	case id == "ldap-disabled-values" || id == "ldap-disabled-mask":
		out["ldap-disabled-attribute"] = "status"
	default:
	}

	return out
}

// flagArgs answers values as arguments, in a fixed order.
func flagArgs(values map[string]string) []string {
	out := make([]string, 0, len(values))

	for _, name := range slices.Sorted(maps.Keys(values)) {
		out = append(out, "--"+name+"="+values[name])
	}

	return out
}

// configWith answers a configuration file that sets s to value.
func configWith(t *testing.T, s *cli.Setting, value string) string {
	t.Helper()

	data, err := json.Marshal(map[string]string{s.File: value})
	if err != nil {
		t.Fatalf("encode the configuration file: %v", err)
	}

	return string(data)
}

// startWith starts serve with value for s from source. It answers what serve
// wrote and the error. The context has ended, so a start that accepts the value
// stops, except for a setting that a later part of the start checks.
func startWith(t *testing.T, s *cli.Setting, source cli.Source, value string) (string, error) {
	t.Helper()

	args := flagArgs(companions(t, s))

	t.Setenv("DUSTPAN_LDAP_BIND_PASSWORD", "reader-password")
	t.Setenv("DUSTPAN_OIDC_CLIENT_SECRET", "client-secret")

	switch source {
	case cli.SourceFlag:
		args = append(args, "--"+s.Flag+"="+value)
	case cli.SourceEnv:
		t.Setenv(s.Env, value)
	case cli.SourceFile:
		args = append(args, "--config="+writeConfig(t, configWith(t, s, value)))
	case cli.SourceDefault:
		t.Fatal("a default is not a source of a wrong value")
	default:
		t.Fatalf("unknown source %q", source)
	}

	ctx, cancel := context.WithTimeout(t.Context(), shutdownWait)
	defer cancel()

	if settingClasses()[settingID(s)].later == "" {
		cancel()
	}

	var logs lockedBuffer

	err := serveWith(ctx, args, &logs, false, 0)

	return logs.String(), err
}

// shutdownWait ends a start that wrongly accepts a value.
const shutdownWait = 20_000_000_000

// sourcesOf answers the sources that can set s.
func sourcesOf(s *cli.Setting) []cli.Source {
	var out []cli.Source

	if s.Flag != "" {
		out = append(out, cli.SourceFlag)
	}

	if s.Env != "" {
		out = append(out, cli.SourceEnv)
	}

	if s.File != "" {
		out = append(out, cli.SourceFile)
	}

	return out
}

// namedInAnotherWay reports whether err names s with another error than a
// RefusalError. The rules of the configuration file name the key. A variable
// with a bad number reads as -1, and the range check of the start names it.
func namedInAnotherWay(s *cli.Setting, source cli.Source, err error) bool {
	if source == cli.SourceFile && errors.Is(err, cli.ErrConfigType) {
		return true
	}

	if errors.Is(err, cli.ErrConfigPassword) || errors.Is(err, cli.ErrFlagPassword) {
		return true
	}

	return s.Kind == cli.KindInt &&
		(strings.Contains(err.Error(), "--"+s.Flag) || strings.Contains(err.Error(), s.Name()))
}

// checkRefused fails when err does not refuse s with its name and its source,
// or when a text shows a part of the value.
func checkRefused(t *testing.T, s *cli.Setting, source cli.Source, output string, err error) {
	t.Helper()

	if err == nil {
		t.Fatal("the start accepts the value: refuse it, or write the reason with WithFreeText or WithUnknownForm")
	}

	if form := leak(output+err.Error(), usageCanary); form != "" {
		t.Errorf("the output or the error shows %s of the value: %v\n%s", form, err, output)
	}

	if namedInAnotherWay(s, source, err) {
		return
	}

	refusal, ok := errors.AsType[*cli.RefusalError](err)
	if !ok {
		t.Fatalf("the error is not a refusal of a setting: %v", err)
	}

	if got := settingID(refusal.Setting()); got != settingID(s) {
		t.Fatalf("the error refuses %s, want %s: %v", got, settingID(s), err)
	}

	want := map[cli.Source]string{
		cli.SourceFlag: "set by the flag", cli.SourceEnv: "set by the variable", cli.SourceFile: "set by the key",
	}[source]
	if !strings.Contains(err.Error(), want) {
		t.Errorf("the error does not name the source %q: %v", want, err)
	}
}

// checkAccepted fails when the start refuses a setting that its declaration
// says accepts every text, or when a text other than the line of the setting
// shows the value.
func checkAccepted(t *testing.T, s *cli.Setting, output string, err error) {
	t.Helper()

	if refusal, ok := errors.AsType[*cli.RefusalError](err); ok && settingID(refusal.Setting()) == settingID(s) {
		t.Fatalf("the start refuses the value: remove WithFreeText or WithUnknownForm: %v", err)
	}

	if err != nil {
		if form := leak(err.Error(), usageCanary); form != "" {
			t.Errorf("the error shows %s of the value: %v", form, err)
		}
	}

	checkShownOnlyInItsLine(t, s, output)
}

// checkShownOnlyInItsLine fails when a line of output shows the value of s. The
// line of the setting can show a free text.
func checkShownOnlyInItsLine(t *testing.T, s *cli.Setting, output string) {
	t.Helper()

	for line := range strings.SplitSeq(output, "\n") {
		if form := leak(line, usageCanary); form != "" &&
			(s.FreeText == "" || !strings.Contains(line, `"msg":"setting"`)) {
			t.Errorf("a line that must not show %s of the value of %s shows it: %s", form, settingID(s), line)
		}
	}
}

// secretVariable reports whether s is a variable that holds a secret itself,
// or a variable that names the file of a secret. A start cannot refuse each
// wrong secret or path in the walk of refused settings, so
// TestNoPlaceShowsASecret reads these.
func secretVariable(s *cli.Setting) bool {
	if s.Flag != "" {
		return false
	}

	if s.Sensitive {
		return true
	}

	if !strings.HasSuffix(s.Env, "_FILE") {
		return false
	}

	direct := cli.ByEnv(strings.TrimSuffix(s.Env, "_FILE"))

	return direct != nil && direct.Sensitive
}

// walkCase is one wrong value of one setting from one source.
type walkCase struct {
	setting *cli.Setting
	source  cli.Source
	name    string
	value   string
}

// walkCases answers a case for each wrong value of each of settings, from each
// of sources that can set it.
func walkCases(settings []*cli.Setting, sources ...cli.Source) []walkCase {
	var out []walkCase

	for _, s := range settings {
		for _, source := range sourcesOf(s) {
			if !slices.Contains(sources, source) {
				continue
			}

			for i, value := range badValues(s) {
				name := settingID(s) + "/" + string(source) + "/" + strconv.Itoa(i)
				out = append(out, walkCase{setting: s, source: source, name: name, value: value})
			}
		}
	}

	return out
}

// startSettings answers the serve settings that a start reads and that are not
// a secret themselves.
func startSettings() []*cli.Setting {
	return slices.DeleteFunc(slices.Clone(cli.ServeSettings()), func(s *cli.Setting) bool {
		return s.StepInput || secretVariable(s)
	})
}

// TestNoStartShowsARefusedValue gives each serve setting a wrong value from
// each source, one at a time. The start must refuse the value and name the
// setting and the source, and no output, log line or error can hold the value.
// The walk reads the declarations, so a new setting is in it.
func TestNoStartShowsARefusedValue(t *testing.T) {
	t.Chdir(t.TempDir())

	for _, c := range walkCases(startSettings(), cli.SourceFlag, cli.SourceEnv, cli.SourceFile) {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("DUSTPAN_ADMIN_TOKEN", adminTestToken)

			if settingID(c.setting) == "DUSTPAN_ADMIN_TOKEN_FILE" {
				t.Setenv("DUSTPAN_ADMIN_TOKEN", "")
			}

			output, err := startWith(t, c.setting, c.source, c.value)

			if startAccepts(c.setting) {
				checkAccepted(t, c.setting, output, err)
			} else {
				checkRefused(t, c.setting, c.source, output, err)
			}
		})
	}
}

// TestNoReloadShowsARefusedValue writes a wrong value of each setting to the
// configuration file of a running server. The reload must fail, and no log
// line can hold the value.
func TestNoReloadShowsARefusedValue(t *testing.T) {
	t.Parallel()

	for _, c := range walkCases(cli.ServeSettings(), cli.SourceFile) {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			checkReload(t, c.setting, c.value)
		})
	}
}

// checkReload writes value for s to the configuration file of a running server
// and reloads it.
func checkReload(t *testing.T, s *cli.Setting, value string) {
	t.Helper()

	// The start needs a database. The fixture sets one in a variable, which
	// would win over the file.
	good := `{}`
	if s.Flag == "database" {
		good = `{"database": "sqlite:/tmp/reload-test.db"}`
	}

	// The other settings are not complete without s, so the start has no check.
	fx := uncheckedReloadFixture(t, good, map[string]string{
		"DUSTPAN_LDAP_BIND_PASSWORD": "reader-password", "DUSTPAN_OIDC_CLIENT_SECRET": "client-secret",
	}, flagArgs(companions(t, s))...)
	fx.write(t, configWith(t, s, value))
	fx.r.reload(t.Context(), triggerPoll)

	// A reload does not open the database. The next start opens it.
	class := settingClasses()[settingID(s)]
	accepts := startAccepts(s) || class.reload != "" || strings.HasPrefix(value, "sqlite:/")

	if got := fx.results.list(); len(got) != 1 || got[0] != accepts {
		t.Fatalf("results = %v, want one result %v:\n%s", got, accepts, fx.logs.String())
	}

	if got := fx.logs.String(); strings.Contains(got, "invalid --") && !strings.Contains(got, ", set by the key ") {
		t.Errorf("the log does not name the source of the value:\n%s", got)
	}

	// A reload does not open a file, so it does not show the path either.
	if form := leak(fx.logs.String(), usageCanary); form != "" && s.FreeText == "" {
		t.Errorf("the log shows %s of the value:\n%s", form, fx.logs.String())
	}
}

// TestSettingClassesNameLiveSettings fails for an entry of settingClasses that
// no serve setting has.
func TestSettingClassesNameLiveSettings(t *testing.T) {
	t.Parallel()

	for id := range settingClasses() {
		if !slices.ContainsFunc(cli.ServeSettings(), func(s *cli.Setting) bool { return settingID(s) == id }) {
			t.Errorf("settingClasses names %s, which is not a serve setting", id)
		}
	}
}

// commandOperands are the arguments that a command needs before it reads its
// settings.
func commandOperands() map[string][]string {
	return map[string][]string{
		"namespace create":       {"acme"},
		"collection create":      {"acme/prod"},
		"collection list":        {"acme"},
		"placement add":          {"acme"},
		"placement list":         {"acme"},
		"placement delete":       {"acme", "plr-aaaaaaaaaaaaaaaaaaaa"},
		"host create-temp-admin": {"alice"},
	}
}

// commandDefaults are good values of the settings that a command needs before
// it reads another one.
func commandDefaults(t *testing.T) map[string]string {
	t.Helper()

	return map[string]string{
		"server": "https://127.0.0.1:1", "backup": "bkp-aaa", "target": "blobs", "namespace": "acme",
		"tool": "pulumi", "project": "*", "stack": "*", "collection": "prod", "reason": "test",
		"database": "sqlite:" + filepath.Join(t.TempDir(), "x.db"), "listen": "127.0.0.1:1",
		"allow-insecure-database": "true",
	}
}

// commandAccepts holds the settings of the other commands that accept every
// text, with the reason. The output can show such a value.
func commandAccepts() map[string]string {
	return map[string]string{
		"dev data-dir": "the path of a directory that dev makes, and that its banner shows",
	}
}

// TestNoCommandShowsARefusedValue gives each setting of each other command a
// wrong value from its flag and from its variable. No output and no error can
// hold the value. The walk reads the command table, so a new command and a new
// flag are in it.
func TestNoCommandShowsARefusedValue(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	for _, command := range commandTable() {
		path := strings.Join(command.Path, " ")

		// serve has its own walk.
		if path == commandServe {
			continue
		}

		settings := slices.DeleteFunc(slices.Clone(command.Settings), func(s *cli.Setting) bool {
			return s.StepInput || commandAccepts()[path+" "+settingID(s)] != ""
		})

		for _, c := range walkCases(settings, cli.SourceFlag, cli.SourceEnv) {
			// The off switch of the host command has no flag.
			if c.source == cli.SourceFlag && c.setting.Flag == "disable-host-recovery" {
				continue
			}

			t.Run(path+"/"+c.name, func(t *testing.T) {
				t.Setenv("DUSTPAN_ADMIN_TOKEN", adminTestToken)

				checkCommand(t, &command, c.setting, c.source, c.value)
			})
		}
	}
}

// checkCommand runs command with a wrong value of s. The context has ended, so
// a command that accepts the value sends no request. For a database URL with a
// local address, the context lasts: a command that accepts the value then
// reaches the connection, whose error shows the names in the URL. Nothing
// listens on the port.
func checkCommand(t *testing.T, command *cli.Command, s *cli.Setting, source cli.Source, value string) {
	t.Helper()

	args := slices.Clone(command.Path)

	defaults := commandDefaults(t)
	for _, other := range command.Settings {
		if good, ok := defaults[other.Flag]; ok && other.Flag != s.Flag {
			args = append(args, "--"+other.Flag+"="+good)
		}
	}

	if source == cli.SourceFlag {
		args = append(args, "--"+s.Flag+"="+value)
	} else {
		t.Setenv(s.Env, value)
	}

	args = append(args, commandOperands()[strings.Join(command.Path, " ")]...)

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	if s.Flag != "database" || !strings.Contains(value, "127.0.0.1") {
		cancel()
	}

	var stdout, stderr bytes.Buffer

	err := run(ctx, args, &stdout, &stderr)
	if err == nil {
		t.Fatalf("run accepts the value: refuse it, or write the reason in commandAccepts:\n%s", stdout.String())
	}

	if output := stdout.String() + stderr.String() + err.Error(); leak(output, usageCanary) != "" {
		t.Errorf("run shows %s of the value: %v\n%s", leak(output, usageCanary), err, output)
	}
}

// TestHostReachesTheConnection proves that the walk above can see a value that a
// lost check lets through: the host command reaches the connection, and its
// error shows the user name and the name of the database, but not the password,
// also when the password has a plain &, ; or =.
func TestHostReachesTheConnection(t *testing.T) {
	t.Parallel()

	raw := strings.Replace(
		rawDatabaseURL("a=b;c&password="+usageCanary), "db.example/app", "127.0.0.1:1/named?sslmode=disable", 1,
	)

	output := outputOf(t, []string{
		"host", "create-temp-admin", "--allow-insecure-database", "--reason=test", "--database=" + raw, "alice",
	})
	if strings.Contains(output, usageCanary) || !strings.Contains(output, "user=app database=named") {
		t.Errorf("output = %q, want the error of the connection and no password", output)
	}
}

// TestAFlagBeforeTheCommandIsNotShown proves that a flag, or a URL, in the
// place of the command does not show its value.
func TestAFlagBeforeTheCommandIsNotShown(t *testing.T) {
	t.Parallel()

	url := fakecred.URL("postgres", "app", usageCanary, "db.example", "app")

	for first, want := range map[string]string{
		"--database=" + url:       "the command comes first",
		"-database=" + url:        "the command comes first",
		"-" + usageCanary:         "the command comes first",
		url:                       "the first word is not a command",
		"DATABASE=" + usageCanary: "the first word is not a command",
	} {
		output := outputOf(t, []string{first, "serve"})
		if strings.Contains(output, usageCanary) || !strings.Contains(output, want) {
			t.Errorf("output = %q, want %q and not the value", output, want)
		}
	}
}
