package server_test

import (
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

// freshStepChanges returns the audit changes with the key freshStep in the
// entries of the installation scope.
func freshStepChanges(t *testing.T, e keyedSettingsEnv) []audit.Change {
	t.Helper()

	var out []audit.Change

	entries := serverEntries(t, e.st)
	for i := range entries {
		for _, c := range entries[i].Changes {
			if c.Key == "freshStep" {
				out = append(out, c)
			}
		}
	}

	return out
}

// TestSettingsRecordTheSkippedFreshStep proves that a change that reduces
// security, on an installation with no console sign-in, writes in its audit
// entry that the server did not ask for the fresh step, and the cause. A
// change that does not reduce security, and a change on an installation with a
// console sign-in, write no such record.
func TestSettingsRecordTheSkippedFreshStep(t *testing.T) {
	t.Parallel()

	reg, err := setting.NewRegistry(append(settingtest.Declarations(), setting.FreshAuthEnabledDeclaration()))
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	e := newKeyedSettingsEnvNoSignIn(t, reg, allowAll{})

	// On to on: not a reduction, no step and no record.
	wantSettingsStatus(
		t, e.patch(t, tokenPatch(settingsURL, `"0"`, "key-skip-on", `{"freshAuthEnabled":true}`)), http.StatusOK,
	)

	if got := freshStepChanges(t, e); len(got) != 0 {
		t.Fatalf("records after a change that adds security = %+v, want none", got)
	}

	// On to off of another switch: a reduction. The server does not ask for the
	// step and says why.
	wantSettingsStatus(
		t, e.patch(t, tokenPatch(settingsURL, `"1"`, "key-switch-on", `{"test.enabled":true}`)), http.StatusOK,
	)
	wantSettingsStatus(
		t, e.patch(t, tokenPatch(settingsURL, `"2"`, "key-skip-off", `{"test.enabled":false}`)), http.StatusOK,
	)

	got := freshStepChanges(t, e)
	if len(got) != 1 || got[0].New != "not asked: the installation has no console sign-in: no-public-url" {
		t.Fatalf("records = %+v, want one record that names the cause no-public-url", got)
	}

	// With a console sign-in the step is asked for and a fresh session gives
	// it: no record of a skip.
	signed := newKeyedSettingsEnvWith(t, reg)

	wantSettingsStatus(
		t, signed.patch(t, tokenPatch(settingsURL, `"0"`, "key-signed-on", `{"freshAuthEnabled":true}`)),
		http.StatusOK,
	)
	wantSettingsStatus(t, signed.patch(t, sessionPatch(`"1"`, `{"freshAuthEnabled":false}`, 0)), http.StatusOK)

	if records := freshStepChanges(t, signed); len(records) != 0 {
		t.Fatalf("records with a console sign-in = %+v, want none", records)
	}
}
