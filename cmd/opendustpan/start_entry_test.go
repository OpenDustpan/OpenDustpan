package main

import (
	"context"
	"flag"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/pkg/audit"
)

// knownEnvironmentSecrets is the number of the settings of environmentSecrets
// when this test was written: six secrets and the six names of their files.
const knownEnvironmentSecrets = 12

// environmentSecrets answers each setting of serve that only a variable sets:
// the secrets of the sign-in providers and of the sinks, and the variables that
// name their files. It leaves out the admin token and the key-encryption key,
// because the start needs a valid value in them.
func environmentSecrets(t *testing.T) []string {
	t.Helper()

	var names []string

	for _, s := range cli.ServeSettings() {
		if s.Flag == "" && s.File == "" && s.Env != adminTokenEnvVar && s.Env != keyEnvVar {
			names = append(names, s.Env)
		}
	}

	if len(names) < knownEnvironmentSecrets {
		t.Fatalf("%d settings that only a variable sets, want %d or more", len(names), knownEnvironmentSecrets)
	}

	return names
}

// recordingServerStore keeps the last entry that it appends.
type recordingServerStore struct{ entry audit.Entry }

func (s *recordingServerStore) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	s.entry = e

	return e, nil
}

// startEntryWith answers the settings of the start entry that serve writes for
// the environment env, by key.
func startEntryWith(t *testing.T, env map[string]string) map[string]audit.Change {
	t.Helper()

	var (
		f     serveFlags
		store recordingServerStore
	)

	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	if err := f.register(fs); err != nil {
		t.Fatalf("register: %v", err)
	}

	lookup := func(name string) (string, bool) {
		value, ok := env[name]

		return value, ok
	}

	if err := f.resolveLayers(fs, lookup); err != nil {
		t.Fatalf("resolveLayers: %v", err)
	}

	f.instanceID = "ins-aaaaaaaaaaaaaaaaaaaa"

	if err := f.writeStartEntry(t.Context(), &store); err != nil {
		t.Fatalf("writeStartEntry: %v", err)
	}

	out := make(map[string]audit.Change, len(store.entry.Changes))
	for _, change := range store.entry.Changes {
		out[change.Key] = change
	}

	return out
}

// notReadByServe answers each declared setting that serve does not read: a
// flag that only other commands take, a variable of dev, and a variable that
// the launcher sets for a step.
func notReadByServe() map[*cli.Setting]bool {
	out := map[*cli.Setting]bool{}

	for _, command := range commandTable() {
		for _, s := range command.Settings {
			out[s] = true
		}
	}

	for _, s := range cli.DevEnvs() {
		out[s] = true
	}

	for _, s := range cli.Settings {
		if s.StepInput {
			out[s] = true
		}
	}

	for _, s := range cli.ServeFlags() {
		delete(out, s)
	}

	return out
}

// TestStartEntryHoldsEachDeclaredSetting proves the start entry holds every
// declared setting, except a setting that only another command, dev or a step
// reads. A new setting that the list of serve leaves out fails this test.
func TestStartEntryHoldsEachDeclaredSetting(t *testing.T) {
	t.Parallel()

	entry := startEntryWith(t, nil)
	skip := notReadByServe()

	for _, s := range cli.Settings {
		_, held := entry[s.Name()]
		if held == skip[s] {
			t.Errorf("setting %s: in the start entry = %v, read by another command only = %v", s.Name(), held, skip[s])
		}
	}
}

// TestStartEntryShowsSecretsAsSet proves the start entry shows each secret of
// the environment, and each variable that names the file of one, as set or not
// set, and never holds the value.
func TestStartEntryShowsSecretsAsSet(t *testing.T) {
	t.Parallel()

	unset := startEntryWith(t, nil)

	for _, name := range environmentSecrets(t) {
		canary := marker(name)
		got := startEntryWith(t, map[string]string{name: canary})

		if got[name].New != "set" || got[name].Layer != "env" {
			t.Errorf("%s with a value = %+v, want set from env", name, got[name])
		}

		if unset[name].New != "not set" || unset[name].Layer != "default" {
			t.Errorf("%s without a value = %+v, want not set from default", name, unset[name])
		}

		for key, change := range got {
			if form := leak(audit.EncodeChanges([]audit.Change{change}), canary); form != "" {
				t.Errorf("the start entry holds %s of %s in %s", form, name, key)
			}
		}
	}
}

// TestStartEntryHidesThePathOfEachKeyFile proves the start entry shows the
// settings that name the file of a key or of the admin tokens as set or not
// set, and never the path: a person can put the key itself there by mistake.
func TestStartEntryHidesThePathOfEachKeyFile(t *testing.T) {
	t.Parallel()

	unset := startEntryWith(t, nil)

	for name, key := range map[string]string{
		"DUSTPAN_KEY_ENCRYPTION_KEY_FILE": "key-encryption-key-file",
		"DUSTPAN_AUDIT_SIGNING_KEY_FILE":  "audit-signing-key-file",
		"DUSTPAN_ADMIN_TOKEN_FILE":        "admin-token-file",
	} {
		canary := marker(name)
		got := startEntryWith(t, map[string]string{name: canary})

		if got[key].New != "set" || got[key].Layer != "env" {
			t.Errorf("%s with a value = %+v, want set from env", key, got[key])
		}

		if unset[key].New != "not set" {
			t.Errorf("%s without a value = %+v, want not set", key, unset[key])
		}

		for other, change := range got {
			if form := leak(audit.EncodeChanges([]audit.Change{change}), canary); form != "" {
				t.Errorf("the start entry holds %s of %s in %s", form, key, other)
			}
		}
	}
}

// readAPI answers the body of a GET of path with the admin token.
func readAPI(t *testing.T, addr, path string) string {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+path, http.NoBody)
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	req.Header.Set("Authorization", "Bearer "+adminTestToken)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}

	body, readErr := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); closeErr != nil {
		t.Errorf("close body: %v", closeErr)
	}

	if readErr != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d, %v", path, resp.StatusCode, readErr)
	}

	return string(body)
}

// waitListening answers the address in the listening line of logs. It fails
// the test when serve ends first or does not listen in time.
func waitListening(t *testing.T, logs *lockedBuffer, done <-chan error) string {
	t.Helper()

	ticker := time.NewTicker(serveStartPoll)
	defer ticker.Stop()

	timeout := time.NewTimer(serveStartTimeout)
	defer timeout.Stop()

	for {
		select {
		case <-ticker.C:
			if addr, ok := listeningAddrJSON(logs.String()); ok {
				return addr
			}
		case err := <-done:
			t.Fatalf("serve stopped before it listened: %v", err)
		case <-timeout.C:
			t.Fatal("serve did not listen in time")
		}
	}
}

// TestServeNeverShowsEnvironmentSecrets starts serve with a canary in the
// variable of each secret and in each variable that names a file. It proves
// that the log, the settings API and the audit API hold no canary, and that
// the log and the audit API name each variable as set. Serve reads the process
// environment, so the test sets it and does not run in parallel.
func TestServeNeverShowsEnvironmentSecrets(t *testing.T) {
	setServeEnv(t, testKeyBase64())
	t.Setenv("DUSTPAN_LOG_LEVEL", "info")

	for _, name := range environmentSecrets(t) {
		t.Setenv(name, marker(name))
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var logs lockedBuffer

	done := make(chan error, 1)
	database := "sqlite:" + filepath.Join(t.TempDir(), "dustpan.db")

	go func() { done <- serve(ctx, []string{"--database", database, "--listen", "127.0.0.1:0"}, &logs) }()

	addr := waitListening(t, &logs, done)
	settings := readAPI(t, addr, "/api/dustpan/v1/settings")
	entries := readAPI(t, addr, "/api/audit/entries?organization=@server")

	cancel()

	if err := <-done; err != nil {
		t.Fatalf("serve: %v", err)
	}

	for _, name := range environmentSecrets(t) {
		for place, text := range map[string]string{
			"the log": logs.String(), "the settings API": settings, "the audit API": entries,
		} {
			if form := leak(text, marker(name)); form != "" {
				t.Errorf("%s holds %s of %s", place, form, name)
			}
		}

		if !strings.Contains(logs.String(), `"key":"`+name+`","value":"set","layer":"env"`) {
			t.Errorf("the log does not show %s as set", name)
		}

		if !strings.Contains(entries, `"key":"`+name+`"`) {
			t.Errorf("the audit API does not show %s", name)
		}
	}
}
