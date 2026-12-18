package server_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

// localPasswordRegistry holds the test settings and the settings of the
// password sign-in.
func localPasswordRegistry(t *testing.T) *setting.Registry {
	t.Helper()

	decls := append(settingtest.Declarations(), localuser.SettingDeclarations()...)

	reg, err := setting.NewRegistry(decls)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	return reg
}

// TestSettingsPatchRefusesTurningThePasswordSignInOffWithNoProvider sends the
// hostile patch directly to the check of the settings handler: the handler of
// the test has no identity provider, so the patch would leave no sign-in
// path. The answer is a 400 with the fixed code, one entry with the outcome
// denied, and no change.
func TestSettingsPatchRefusesTurningThePasswordSignInOffWithNoProvider(t *testing.T) {
	t.Parallel()

	const code = "local-user.no-sign-in-path"

	tests := []struct {
		name string
		body string
	}{
		{"off alone", `{"signIn.localPassword.enabled":"false"}`},
		{"off with another key", `{"signIn.localPassword.enabled":"false","` + settingtest.KeyLimit + `":3}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := newSettingsEnvWith(t, localPasswordRegistry(t), nil)
			r := e.patchFrom(t, `"0"`, tt.body)

			wantSettingsStatus(t, r, http.StatusBadRequest)

			if !strings.Contains(r.body, `"errorCode":"`+code+`"`) ||
				!strings.Contains(r.body, "signIn.localPassword.enabled") {
				t.Fatalf("body = %s", r.body)
			}

			entries := serverEntries(t, e.st)
			if len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied || entries[0].Reason != code {
				t.Fatalf("entries = %+v, want one entry with outcome denied and reason %q", entries, code)
			}

			if etag := e.do(t, getCall(settingsURL)).header.Get("ETag"); etag != `"0"` {
				t.Fatalf("ETag after the refusal = %q, want \"0\": the change must write nothing", etag)
			}
		})
	}
}

// TestSettingsPatchLeavesOtherLocalPasswordChangesAlone proves that the check
// refuses only the lock-out: a change of another key, and a change of the
// switch to "true", still run.
func TestSettingsPatchLeavesOtherLocalPasswordChangesAlone(t *testing.T) {
	t.Parallel()

	e := newSettingsEnvWith(t, localPasswordRegistry(t), nil)

	wantSettingsStatus(t, e.patchFrom(t, `"0"`, `{"`+settingtest.KeyLimit+`":3}`), http.StatusOK)
	wantSettingsStatus(t, e.patchFrom(t, `"1"`, `{"signIn.localPassword.enabled":"true"}`), http.StatusOK)
}
