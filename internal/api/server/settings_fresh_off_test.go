package server_test

import (
	"context"
	"flag"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

// freshAuthRegistry returns the registry of the test settings and
// freshAuthEnabled.
func freshAuthRegistry(t *testing.T) *setting.Registry {
	t.Helper()

	reg, err := setting.NewRegistry(append(settingtest.Declarations(), setting.FreshAuthEnabledDeclaration()))
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	return reg
}

// lenientStore is a settings store that takes each change as a change with a
// fresh authentication, so the service rule never refuses.
type lenientStore struct{ setting.Store }

func (s lenientStore) Update(
	ctx context.Context, scope setting.Scope, fence namespace.Fence, in setting.ChangeInput,
) (setting.Result, error) {
	in.Fresh = setting.FreshStepPassed

	return s.Store.Update(ctx, scope, fence, in)
}

// deniedFreshSteps counts the denied entries of the installation scope that
// name the code of a missing fresh step.
func deniedFreshSteps(t *testing.T, e keyedSettingsEnv) int {
	t.Helper()

	count := 0

	entries := serverEntries(t, e.st)
	for i := range entries {
		if entries[i].Outcome == audit.OutcomeDenied && entries[i].Reason == errcode.MFAFreshStepRequired {
			count++
		}
	}

	return count
}

// checkFreshAuthOffRefused sends each patch that turns freshAuthEnabled off
// to e, which has no console sign-in, and checks the refusal: 403 with the
// code and the option, one denied audit entry, and no change.
func checkFreshAuthOffRefused(t *testing.T, e keyedSettingsEnv) {
	t.Helper()

	wantSettingsStatus(t, e.patch(t, tokenPatch(settingsURL, `"0"`, "key-on",
		`{"freshAuthEnabled":true,"test.enabled":true}`)), http.StatusOK)

	for name, body := range map[string]string{
		"false":                `{"freshAuthEnabled":false}`,
		"null":                 `{"freshAuthEnabled":null}`,
		"beside a weaker edit": `{"freshAuthEnabled":false,"test.enabled":false}`,
	} {
		before, deniedBefore := len(serverEntries(t, e.st)), deniedFreshSteps(t, e)
		r := e.patch(t, tokenPatch(settingsURL, `"1"`, "key-"+strings.ReplaceAll(name, " ", "-"), body))
		wantSettingsStatus(t, r, http.StatusForbidden)

		for _, want := range []string{
			settingsFreshCode, "--fresh-auth-enabled=false", "DUSTPAN_FRESH_AUTH_ENABLED=false",
		} {
			if !strings.Contains(r.body, want) {
				t.Errorf("%s: body = %s, want %s", name, r.body, want)
			}
		}

		if got := len(serverEntries(t, e.st)); got != before+1 {
			t.Fatalf("%s: new entries = %d, want 1", name, got-before)
		}

		if got := deniedFreshSteps(t, e); got != deniedBefore+1 {
			t.Errorf("%s: new denied entries with the reason = %d, want 1", name, got-deniedBefore)
		}
	}

	got := e.read(t)
	if got.header.Get("ETag") != `"1"` ||
		!isTrue(decodeSettings(t, got)[setting.SettingFreshAuthEnabled]["value"]) {
		t.Fatalf("a refused change moved the settings: ETag %q, body %s", got.header.Get("ETag"), got.body)
	}
}

// TestFreshAuthOffWithNoSignInIsRefused proves the refusal on a handler with
// no console sign-in, for each layer alone and for both. This is the handler
// of a server with no provider and no public address that the sign-in accepts,
// and of an embedder that gives no sign-in.
func TestFreshAuthOffWithNoSignInIsRefused(t *testing.T) {
	t.Parallel()

	t.Run("both layers", func(t *testing.T) {
		t.Parallel()
		checkFreshAuthOffRefused(t, newKeyedSettingsEnvNoSignIn(t, freshAuthRegistry(t)))
	})

	t.Run("the handler alone", func(t *testing.T) {
		t.Parallel()
		checkFreshAuthOffRefused(t, newKeyedSettingsEnvPick(t, freshAuthRegistry(t), allowAll{}, keyedPick{
			signIn: noSignIn, static: nil,
			store: func(s setting.Store) setting.Store { return lenientStore{Store: s} },
		}))
	})

	t.Run("the service alone", func(t *testing.T) {
		t.Parallel()

		e := newKeyedSettingsEnvNoSignIn(t, freshAuthRegistry(t))
		// The policy of the handler asks for no step, so its check passes.
		e.h.SetFreshPolicy(freshstep.NewPolicy(func(context.Context) (bool, error) { return false, nil }))
		checkFreshAuthOffRefused(t, e)
	})
}

// TestFreshAuthDeleteUnderALockToOn checks the delete of the database value
// under a lock to on, for each layer alone. A delete that removes nothing
// changes nothing, so it does not stop the edits beside it.
func TestFreshAuthDeleteUnderALockToOn(t *testing.T) {
	t.Parallel()

	// The service rule never refuses, so the handler alone must.
	lenient := func(s setting.Store) setting.Store { return lenientStore{Store: s} }

	const body = `{"freshAuthEnabled":null,"test.enabled":false}`

	for name, tc := range map[string]struct {
		store  func(setting.Store) setting.Store
		stored string
		want   int
	}{
		"stored on, both layers":        {nil, "true", http.StatusForbidden},
		"stored on, the handler alone":  {lenient, "true", http.StatusForbidden},
		"stored off":                    {nil, "false", http.StatusOK},
		"nothing stored":                {nil, "", http.StatusOK},
		"nothing stored, handler alone": {lenient, "", http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			lock := &lateLayer{layer: nil}
			e := newKeyedSettingsEnvPick(t, freshAuthRegistry(t), allowAll{}, keyedPick{
				signIn: noSignIn, static: lock, store: tc.store,
			})

			seed := `{"test.enabled":true}`
			if tc.stored != "" {
				seed = `{"test.enabled":true,"freshAuthEnabled":` + tc.stored + `}`
			}

			wantSettingsStatus(t, e.patch(t, tokenPatch(settingsURL, `"0"`, "key-seed", seed)), http.StatusOK)

			lock.layer = freshAuthLayer(t, []string{"--fresh-auth-enabled=true"}, nil, nil)

			wantSettingsStatus(t, e.patch(t, tokenPatch(settingsURL, `"1"`, "key-delete", body)), tc.want)
		})
	}
}

// lateLayer is a static layer that a test sets after the first change, as a
// restart with an option does.
type lateLayer struct{ layer *cli.StaticLayer }

func (l *lateLayer) Lookup(key string) (setting.StaticValue, bool) {
	if l.layer == nil {
		return setting.StaticValue{Source: "", Value: "", By: ""}, false
	}

	return l.layer.Lookup(key)
}

// TestFreshAuthLockOfTheOption proves the lock from the option, the variable
// and the file key to the settings API: the read shows the source, and a
// change of the key answers the locked error that names the source.
func TestFreshAuthLockOfTheOption(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		args   []string
		env    map[string]string
		file   cli.ConfigFile
		source string
		by     string
	}{
		"flag": {[]string{"--fresh-auth-enabled=false"}, nil, nil, "flag", "--fresh-auth-enabled"},
		"variable": {
			nil, map[string]string{"DUSTPAN_FRESH_AUTH_ENABLED": "false"}, nil, "env", "DUSTPAN_FRESH_AUTH_ENABLED",
		},
		"file": {nil, nil, cli.ConfigFile{"freshAuthEnabled": "false"}, "file", "freshAuthEnabled"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newKeyedSettingsEnvPick(t, freshAuthRegistry(t), allowAll{}, keyedPick{
				signIn: noSignIn, static: freshAuthLayer(t, tc.args, tc.env, tc.file), store: nil,
			})

			got := decodeSettings(t, e.read(t))[setting.SettingFreshAuthEnabled]
			if !isFalse(got["value"]) || !isTrue(got["locked"]) || got["source"] != tc.source {
				t.Fatalf("freshAuthEnabled = %v, want false, locked, source %s", got, tc.source)
			}

			r := e.patch(t, tokenPatch(settingsURL, `"0"`, "key-locked", `{"freshAuthEnabled":true}`))
			wantSettingsStatus(t, r, http.StatusConflict)

			if !strings.Contains(r.body, "settings.locked") || !strings.Contains(r.body, tc.by) {
				t.Fatalf("body = %s, want settings.locked and %s", r.body, tc.by)
			}
		})
	}
}

// freshAuthLayer returns the static layer of a start of serve with args, env
// and file.
func freshAuthLayer(t *testing.T, args []string, env map[string]string, file cli.ConfigFile) *cli.StaticLayer {
	t.Helper()

	fs := flag.NewFlagSet("serve", flag.ContinueOnError)

	if err := cli.ByFlag("fresh-auth-enabled").Bool(fs, new(bool)); err != nil {
		t.Fatalf("register the flag: %v", err)
	}

	if err := fs.Parse(args); err != nil {
		t.Fatalf("parse: %v", err)
	}

	lookup := func(key string) (string, bool) {
		v, ok := env[key]

		return v, ok
	}

	resolved, err := cli.Resolve(fs, []*cli.Setting{cli.ByFlag("fresh-auth-enabled")}, lookup, file)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	return cli.NewStaticLayer(resolved)
}
