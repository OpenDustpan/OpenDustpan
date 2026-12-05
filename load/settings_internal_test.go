package main

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
)

// TestHarnessServerDeclaresTheReachSetting proves that the registry of the
// settings of the harness server holds the reach setting. Without the
// declaration the authorizer cannot read the setting, and the decision of each
// caller that the reach setting limits fails closed.
func TestHarnessServerDeclaresTheReachSetting(t *testing.T) {
	t.Parallel()

	served := openSmokeServer(t, "load-settings")

	req, err := http.NewRequestWithContext(
		t.Context(), http.MethodGet, served.urls[0]+"/api/dustpan/v1/settings", http.NoBody,
	)
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}

	req.Header.Set(authHeader, tfeScheme+harnessToken())

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("list the settings: %v", err)
	}

	body, err := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); err != nil || closeErr != nil {
		t.Fatalf("read the settings: %v %v", err, closeErr)
	}

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list the settings = %d %s, want 200", resp.StatusCode, body)
	}

	if !strings.Contains(string(body), access.SettingInstallationGrantsReachNamespaces) {
		t.Fatalf("the settings %s do not hold %s", body, access.SettingInstallationGrantsReachNamespaces)
	}
}
