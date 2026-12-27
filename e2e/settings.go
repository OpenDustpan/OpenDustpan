//go:build e2e

package e2e

import (
	"net/http"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/pkg/dustpan"
)

// settingsCoveringTest names the test that proves the routes of the settings
// resource instead of a CLI: no CLI reads or changes the settings of the
// installation or of a namespace.
const settingsCoveringTest = "TestSettings"

// settingsAllowEntries returns the routes of the settings resource of the
// installation and of a namespace. The steps of settingsCoveringTest drive
// them through the server of each store with the token of the administrator.
func settingsAllowEntries() []AllowEntry {
	reason := "Console route: no CLI reads or changes the settings resource. " +
		"The harness steps call it with the administrator token and check the answer."

	paths := []string{
		"/api/dustpan/v1/settings",
		"/api/dustpan/v1/namespaces/{namespace}/settings",
	}

	methods := []string{http.MethodGet, http.MethodPatch}
	entries := make([]AllowEntry, 0, len(paths)*len(methods))

	for _, path := range paths {
		for _, method := range methods {
			entries = append(entries, AllowEntry{
				Method: method, Path: path, CoveringTest: settingsCoveringTest, Reason: reason,
			})
		}
	}

	return append(entries, ipAllowlistViewAllowEntries()...)
}

// ipAllowlistsTest is the test that covers the routes of the IP allowlists.
const ipAllowlistsTest = "TestIPAllowlists"

// ipAllowlistViewAllowEntries returns the routes of the view of the IP
// allowlist of a namespace. The steps of TestIPAllowlists set and read the
// list of a namespace through the view.
func ipAllowlistViewAllowEntries() []AllowEntry {
	reason := "Console route: no CLI reads or changes the IP allowlist of a namespace. " +
		"The harness steps call it with a session of the site administrator and check the answer."

	const view = "/api/dustpan/v1/namespaces/{namespace}/settings/ip-allowlist"

	return []AllowEntry{
		{Method: http.MethodGet, Path: view, CoveringTest: ipAllowlistsTest, Reason: reason},
		{Method: http.MethodPatch, Path: view, CoveringTest: ipAllowlistsTest, Reason: reason},
	}
}

// AdminToken returns the token of the bootstrap administrator of the
// environment, for a step that sends a request with its own headers.
func (e *Env) AdminToken() string { return e.token }

// TokenB returns the second bootstrap admin token of the environment.
func (e *Env) TokenB() string { return e.tokenB }

// settingStoreOptions returns the option that gives the in-process server the
// settings resource of the built-in store, with the declarations of the binary.
// The in-process server has no flags, so its static layer sets nothing.
func settingStoreOptions(builtin *dustpan.BuiltinStore) []dustpan.Option {
	declarations := append(cli.SettingDeclarations(), builtin.SettingDeclarations()...)

	return []dustpan.Option{dustpan.WithSettings(builtin.SettingStore(), declarations, nil)}
}
