package server_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

const fullSyncBody = `{"principal.fullSync":true}`

func fullSyncEnv(t *testing.T, deny ...identity.Action) keyedSettingsEnv {
	t.Helper()

	reg, err := setting.NewRegistry(append(settingtest.Declarations(), principal.FullSyncSettingDeclarations()...))
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	denied := map[identity.Action]bool{}
	for _, action := range deny {
		denied[action] = true
	}

	return newKeyedSettingsEnvAs(t, reg, selectiveAuthorizer{deny: denied})
}

// settingsEntries counts the change entries of the settings of the
// installation by outcome.
func settingsEntries(t *testing.T, e keyedSettingsEnv) map[audit.Outcome]int {
	t.Helper()

	out := map[audit.Outcome]int{}

	entries := serverEntries(t, e.st)
	for i := range entries {
		if entries[i].Action == string(identity.ActionServerManageSettings) {
			out[entries[i].Outcome]++
		}
	}

	return out
}

// TestFullSyncRefusesACallerWithLess is the table of the callers that hold
// server:manage-settings and must not change full sync. Each refusal keeps the
// value and writes one denied entry.
func TestFullSyncRefusesACallerWithLess(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		deny identity.Action
	}{
		{"no server:manage-sign-in", identity.ActionServerManageSignIn},
		// A custom role can hold both setting actions. Its holder is not a
		// site administrator, and full sync covers the group of the site
		// administrators.
		{"not a site administrator", identity.ActionServerRestoreAccess},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := fullSyncEnv(t, tt.deny)

			wantSettingsStatus(t, e.patch(t, sessionPatch(`"0"`, fullSyncBody, 0)), http.StatusForbidden)

			if n := settingsEntries(t, e); n[audit.OutcomeSuccess] != 0 || n[audit.OutcomeDenied] != 1 {
				t.Fatalf("entries by outcome = %v, want one denied entry only", n)
			}

			if got := e.read(t); got.header.Get("ETag") != `"0"` {
				t.Fatalf("a refused change moved the settings: ETag %q", got.header.Get("ETag"))
			}

			other := e.patch(t, tokenPatch(settingsURL, `"0"`, "key-other", `{"test.label":"blue"}`))
			wantSettingsStatus(t, other, http.StatusOK)
		})
	}
}

// TestFullSyncChange proves that each change of full sync, on and off, needs a
// fresh step and writes one entry with the old and the new value.
func TestFullSyncChange(t *testing.T) {
	t.Parallel()

	e := fullSyncEnv(t)

	if got := e.read(t).body; !strings.Contains(got, `"key":"principal.fullSync"`) {
		t.Fatalf("read = %s, want the key principal.fullSync", got)
	}

	steps := []struct{ etag, body, old, next string }{
		{`"0"`, fullSyncBody, "false", "true"},
		{`"1"`, `{"principal.fullSync":false}`, "true", "false"},
	}

	for i, step := range steps {
		stale := e.patch(t, tokenPatch(settingsURL, step.etag, "key-token-"+step.next, step.body))
		wantSettingsStatus(t, stale, http.StatusForbidden)

		if !strings.Contains(stale.body, settingsFreshCode) {
			t.Fatalf("body = %s, want the code mfa.fresh-step-required", stale.body)
		}

		wantSettingsStatus(t, e.patch(t, sessionPatch(step.etag, step.body, 0)), http.StatusOK)

		if n := settingsEntries(t, e)[audit.OutcomeSuccess]; n != i+1 {
			t.Fatalf("change entries = %d, want %d", n, i+1)
		}

		if !hasFullSyncEntry(t, e, step.old, step.next) {
			t.Fatalf("no change entry from %s to %s", step.old, step.next)
		}
	}
}

func hasFullSyncEntry(t *testing.T, e keyedSettingsEnv, old, next string) bool {
	t.Helper()

	entries := serverEntries(t, e.st)
	for i := range entries {
		for _, c := range entries[i].Changes {
			if entries[i].Outcome == audit.OutcomeSuccess && c.Key == principal.SettingFullSync &&
				c.Old != nil && *c.Old == old && c.New == next {
				return true
			}
		}
	}

	return false
}
