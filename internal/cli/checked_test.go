package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/pkg/setting"
)

// allComponents are the components of a process that runs the whole server.
func allComponents() []string { return []string{cli.ComponentAPI, cli.ComponentWorker} }

// canaryFile answers a file that sets each text setting that is not sensitive
// to a value of its own with the canary, and the declarations in it by key.
func canaryFile() (cli.ConfigFile, map[string]*cli.Setting) {
	file := cli.ConfigFile{}
	settings := map[string]*cli.Setting{}

	for _, s := range cli.ServeSettings() {
		if s.File != "" && s.Kind == cli.KindString && !s.Sensitive {
			file[s.File] = s.File + "-" + canaryValue
			settings[s.File] = s
		}
	}

	return file, settings
}

// resolveServe resolves the serve settings from file.
func resolveServe(t *testing.T, file cli.ConfigFile) []cli.Resolved {
	t.Helper()

	resolved, err := cli.Resolve(serveFlagSet(t), cli.ServeSettings(), mapLookup(nil), file)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	return resolved
}

// TestAValueWithNoCheckShowsNowhere gives each text setting a value and marks
// none. The log of the settings, the line about two layers, the log and the
// audit entry of a reload, the audit entry of a start, the settings API and fmt
// must not show it. The walk reads the declarations, so a new setting is in it.
func TestAValueWithNoCheckShowsNowhere(t *testing.T) {
	t.Parallel()

	file, settings := canaryFile()
	resolved := resolveServe(t, file)
	changes := cli.Changes(resolveServe(t, nil), resolved)

	if len(changes) != len(settings) {
		t.Fatalf("got %d changes, want %d", len(changes), len(settings))
	}

	var logs bytes.Buffer

	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	cli.LogSettings(t.Context(), logger, resolved)
	cli.LogOverrides(t.Context(), logger, resolved)
	cli.LogChanges(t.Context(), logger, changes)

	entries, err := json.Marshal([]any{
		changes, cli.SettingsEntry("config-file", "ins-a", time.Unix(0, 0), cli.AuditSettings(resolved)),
	})
	if err != nil {
		t.Fatalf("encode the entries: %v", err)
	}

	layer := cli.NewStaticLayer(resolved)
	static := map[string]string{}

	for key := range settings {
		value, ok := layer.Lookup(key)
		if !ok || value.Value != "set" && value.Value != "" {
			t.Errorf("the settings API shows %s = %q, %v, want set", key, value.Value, ok)
		}

		static[key] = value.By
	}

	for place, text := range map[string]string{
		"the log": logs.String(), "an audit entry": string(entries), "the settings API": fmt.Sprint(static),
		"%v": fmt.Sprintf("%v", resolved), "%+v": fmt.Sprintf("%+v", resolved), "%#v": fmt.Sprintf("%#v", resolved),
	} {
		if strings.Contains(text, canaryValue) {
			t.Errorf("%s shows a value that no check marked: %s", place, text)
		}
	}

	for key, line := range linesByLevel(t, bytes.NewBuffer(logs.Bytes()), "INFO") {
		if settings[key] != nil && line["value"] != "set" {
			t.Errorf("the log shows %s = %v, want set", key, line["value"])
		}
	}
}

// TestMarkCheckedMarksOneSetting proves that a check shows the value of its own
// setting and of no other.
func TestMarkCheckedMarksOneSetting(t *testing.T) {
	t.Parallel()

	file, _ := canaryFile()
	resolved := resolveServe(t, file)
	cli.MarkChecked(resolved, allComponents(), "installation")

	for i := range resolved {
		r := &resolved[i]
		if shows := strings.Contains(r.Shown(), canaryValue); shows != (r.Setting.Flag == "installation") {
			t.Errorf("%s shows its value: %v", r.Setting.Name(), shows)
		}
	}
}

// TestAWorkerMarksNoSettingOfTheAPI proves that a process does not mark a
// setting that it does not read, also when a caller asks for it.
func TestAWorkerMarksNoSettingOfTheAPI(t *testing.T) {
	t.Parallel()

	file, _ := canaryFile()
	resolved := resolveServe(t, file)
	markFor(resolved, cli.ComponentWorker)

	for i := range resolved {
		r := &resolved[i]
		if r.Source == cli.SourceDefault || r.Setting.Sensitive {
			continue
		}

		want := cli.ComponentOnly(r.Setting.Flag) != cli.ComponentAPI && !r.Setting.FilePath
		if got := strings.Contains(r.Shown(), canaryValue); got != want {
			t.Errorf("a worker shows %s: %v, want %v", r.Setting.Name(), got, want)
		}
	}
}

// markFor marks each setting as a process with components does.
func markFor(resolved []cli.Resolved, components ...string) {
	cli.MarkDeclared(resolved, components)

	for i := range resolved {
		cli.MarkChecked(resolved, components, resolved[i].Setting.Flag, resolved[i].Setting.Env)
	}
}

// TestFreeTextSettings holds the list of the settings that accept every text.
// A new one is a decision of a person, because the log shows its value with no
// check.
func TestFreeTextSettings(t *testing.T) {
	t.Parallel()

	var got []string

	for _, s := range cli.ServeSettings() {
		if s.FreeText == "" {
			continue
		}

		got = append(got, s.Flag)

		if s.Sensitive || s.URL || s.Kind != cli.KindString {
			t.Errorf("--%s cannot be a free text: it is sensitive, a URL, a bool or a number", s.Flag)
		}
	}

	slices.Sort(got)

	want := []string{
		"blob-dir", "console-csp", "ldap-disabled-values", "ldap-display-name", "oidc-display-name", "oidc-scopes",
	}
	if !slices.Equal(got, want) {
		t.Errorf("free text settings = %v, want %v", got, want)
	}
}

// TestUnknownFormSettings holds the list of the settings with a value that the
// start accepts and does not recognize. No declaration of such a setting marks
// its value.
func TestUnknownFormSettings(t *testing.T) {
	t.Parallel()

	var (
		got      []string
		resolved []cli.Resolved
	)

	for _, s := range cli.ServeSettings() {
		if s.UnknownForm != "" {
			got = append(got, s.Flag)

			if s.FreeText != "" {
				t.Errorf("--%s is a free text too, so its value shows", s.Flag)
			}
		}
	}

	slices.Sort(got)

	want := []string{
		"console-content-type-options", "console-frame-options", "console-hsts", "oidc-client-id", "s3-region",
	}
	if !slices.Equal(got, want) {
		t.Errorf("settings of an unknown form = %v, want %v", got, want)
	}

	file, _ := canaryFile()
	resolved = resolveServe(t, file)
	cli.MarkDeclared(resolved, allComponents())

	for i := range resolved {
		if r := &resolved[i]; r.Setting.UnknownForm != "" && r.Checked() {
			t.Errorf("the declaration of --%s marks its value", r.Setting.Flag)
		}
	}
}

// TestKeepChecksKeepsOnlyAnEqualValue proves that a reload shows a value that
// the start checked, and not a new one. A path stays set even when the start
// checked the same path.
func TestKeepChecksKeepsOnlyAnEqualValue(t *testing.T) {
	t.Parallel()

	start := resolveServe(t, cli.ConfigFile{"installation": "acme", "tls-cert": "/a", "tls-key": "/b"})
	cli.MarkChecked(start, allComponents(), "installation", "tls-cert", "tls-key")

	reload := resolveServe(t, cli.ConfigFile{
		"installation": "acme", "tls-cert": "/a", "tls-key": "/" + canaryValue,
	})
	cli.KeepChecks(start, reload)

	installation := resolvedFor(t, reload, "installation")
	cert, key := resolvedFor(t, reload, "tls-cert"), resolvedFor(t, reload, "tls-key")
	if installation.Shown() != "acme" || cert.Shown() != "set" || key.Shown() != "set" {
		t.Errorf("installation = %q, tls-cert = %q, tls-key = %q, want acme, set and set",
			installation.Shown(), cert.Shown(), key.Shown())
	}
}

// TestALosingValueIsNeverShown proves that the line about two layers shows the
// value that applies, that a losing value is set, and that it says whether the
// values are equal only for a setting that may show a value. A sensitive
// setting shows no comparison.
func TestALosingValueIsNeverShown(t *testing.T) {
	t.Parallel()

	const database = "sqlite:/tmp/" + canaryValue

	file := cli.ConfigFile{
		"installation": canaryValue, "s3-region": canaryValue, "database": database, "max-state-bytes": "7",
		"tls-cert": "/tmp/" + canaryValue,
	}
	env := map[string]string{
		"DUSTPAN_INSTALLATION": "acme", "DUSTPAN_S3_REGION": canaryValue, "DUSTPAN_DATABASE": database,
		"DUSTPAN_MAX_STATE_BYTES": "7", "DUSTPAN_TLS_CERT": "/tmp/" + canaryValue,
	}

	resolved, err := cli.Resolve(serveFlagSet(t), cli.ServeSettings(), mapLookup(env), file)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	cli.MarkChecked(resolved, allComponents(), "installation")

	var logs bytes.Buffer

	cli.LogOverrides(t.Context(), slog.New(slog.NewJSONHandler(&logs, nil)), resolved)

	if strings.Contains(logs.String(), canaryValue) {
		t.Errorf("the line shows a value that lost: %s", logs.String())
	}

	want := map[string]logLine{
		"installation":    {"env": "acme", "file": "set", "values": "different"},
		"s3-region":       {"env": "set", "file": "set", "values": "equal"},
		"database":        {"env": "set", "file": "set"},
		"max-state-bytes": {"env": "set", "file": "set", "values": "equal"},
		"tls-cert":        {"env": "set", "file": "set"},
	}

	got := linesByLevel(t, &logs, "WARN")
	if !slices.Equal(slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want))) {
		t.Fatalf("lines = %v, want %v", got, want)
	}

	for key, attrs := range want {
		for attr, value := range attrs {
			if got[key][attr] != value {
				t.Errorf("%s: %s = %v, want %v", key, attr, got[key][attr], value)
			}
		}
	}
}

// TestStaticLayerChecksALiveSetting proves that the layer holds the value of a
// live setting only when the check of its declaration accepts it: the server
// reads the value from the layer.
func TestStaticLayerChecksALiveSetting(t *testing.T) {
	t.Parallel()

	for value, want := range map[string]string{"high-contrast": "high-contrast", canaryValue + " X": "set"} {
		layer := cli.NewStaticLayer(resolveServe(t, cli.ConfigFile{"branding.preset": value}))
		checkStatic(t, layer, "branding.preset", staticWant{setting.SourceFile, want, "branding.preset"})
	}
}

// TestDigestDoesNotDependOnTheChecks proves that a worker and an API process
// with the same configuration get the same digest, and that a change of a value
// with no mark changes it.
func TestDigestDoesNotDependOnTheChecks(t *testing.T) {
	t.Parallel()

	registry, err := setting.NewRegistry(cli.SettingDeclarations())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	digest := func(region string, components ...string) string {
		resolved := resolveServe(t, cli.ConfigFile{"s3-region": region, "console-dir": "/console"})
		markFor(resolved, components...)

		return cli.NewStaticLayer(resolved).Digest(registry)
	}

	api, worker, none := digest("a", allComponents()...), digest("a", cli.ComponentWorker), digest("a")
	if api != worker || api != none {
		t.Errorf("digests = %s, %s and %s, want equal ones", api, worker, none)
	}

	if digest("b") == none {
		t.Error("the digest does not see a changed value that has no mark")
	}
}

// filePathInputs answers a value that holds the canary for each file path
// setting: from the configuration file or from the environment.
func filePathInputs() (cli.ConfigFile, map[string]string) {
	file := cli.ConfigFile{}
	env := map[string]string{}

	for _, s := range cli.ServeSettings() {
		if !s.FilePath {
			continue
		}

		if s.File != "" {
			file[s.File] = "/tmp/" + canaryValue + "-" + s.File
		} else if s.Env != "" {
			env[s.Env] = "/tmp/" + canaryValue + "-" + s.Env
		}
	}

	return file, env
}

// logFilePathSettings answers the log text and the encoded audit entry of
// resolved.
func logFilePathSettings(t *testing.T, resolved []cli.Resolved) (string, []byte) {
	t.Helper()

	var logs bytes.Buffer

	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	cli.LogSettings(t.Context(), logger, resolved)
	cli.LogOverrides(t.Context(), logger, resolved)
	cli.LogChanges(t.Context(), logger, cli.Changes(nil, resolved))

	entries, err := json.Marshal(cli.AuditSettings(resolved))
	if err != nil {
		t.Fatalf("encode the entry: %v", err)
	}

	return logs.String(), entries
}

// checkFilePathSettingsShown proves that each file path setting in resolved
// shows only set in the resolution and in the settings API.
func checkFilePathSettingsShown(t *testing.T, resolved []cli.Resolved) {
	t.Helper()

	layer := cli.NewStaticLayer(resolved)

	for i := range resolved {
		r := &resolved[i]
		if !r.Setting.FilePath {
			continue
		}

		if r.Shown() != "set" {
			t.Errorf("%s shows %q, want set", r.Setting.Name(), r.Shown())
		}

		if r.Setting.File == "" {
			continue
		}

		if value, ok := layer.Lookup(r.Setting.File); !ok || value.Value != "set" {
			t.Errorf("the settings API shows %s = %q, %v, want set", r.Setting.File, value.Value, ok)
		}
	}
}

// TestFilePathSettingsShowPresenceOnly proves that a setting that holds a file
// path shows only set or not set in the log, the audit entry and the settings
// API, also when the process checked the path.
func TestFilePathSettingsShowPresenceOnly(t *testing.T) {
	t.Parallel()

	file, env := filePathInputs()

	resolved, err := cli.Resolve(serveFlagSet(t), cli.ServeSettings(), mapLookup(env), file)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	markFor(resolved, allComponents()...)
	logs, entries := logFilePathSettings(t, resolved)
	checkFilePathSettingsShown(t, resolved)

	for place, text := range map[string]string{
		"the log": logs, "an audit entry": string(entries),
	} {
		if strings.Contains(text, canaryValue) {
			t.Errorf("%s shows a file path: %s", place, text)
		}
	}
}
