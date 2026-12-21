package pulumi_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/stack"
)

// TestStartDropsUnacceptableCLIVersion checks that a start stores the CLI
// version of the User-Agent only when it is a release version, and that the
// start answers the journal version of the gate whatever the User-Agent
// holds. A User-Agent whose version the allowlist refuses stores no version.
func TestStartDropsUnacceptableCLIVersion(t *testing.T) {
	t.Parallel()

	// A version of 200 bytes: three dot-separated parts of digits, longer
	// than any release.
	longVersion := "3." + strings.Repeat("9", 196) + ".0"
	// Leading zeros count toward the limit but disappear in the stored version.
	atLimit := strings.Repeat("0", 25) + "3.268.0"

	tests := []struct {
		name           string
		userAgent      string
		wantStored     string
		wantJournalVer int
	}{
		{
			name:           "a pre-release stores no version",
			userAgent:      "pulumi-cli/1 (3.268.0-rc1; linux)",
			wantStored:     "",
			wantJournalVer: 0,
		},
		{
			name:           "a 200-byte version stores no version",
			userAgent:      "pulumi-cli/1 (" + longVersion + "; linux)",
			wantStored:     "",
			wantJournalVer: 0,
		},
		{
			name:           "32 bytes after a leading v",
			userAgent:      "pulumi-cli/1 (v" + atLimit + "; linux)",
			wantStored:     "3.268.0",
			wantJournalVer: 2,
		},
		{
			name:           "32 bytes without a leading v",
			userAgent:      "pulumi-cli/1 (" + atLimit + "; linux)",
			wantStored:     "3.268.0",
			wantJournalVer: 2,
		},
		{
			name:           "33 bytes after a leading v",
			userAgent:      "pulumi-cli/1 (v0" + atLimit + "; linux)",
			wantStored:     "",
			wantJournalVer: 0,
		},
		{
			name:           "33 bytes without a leading v",
			userAgent:      "pulumi-cli/1 (0" + atLimit + "; linux)",
			wantStored:     "",
			wantJournalVer: 0,
		},
		{
			name:           "200 bytes with leading zeros",
			userAgent:      "pulumi-cli/1 (" + strings.Repeat("0", 193) + "3.268.0; linux)",
			wantStored:     "",
			wantJournalVer: 0,
		},
		{
			name:           "a version of three 19-digit parts stores no version",
			userAgent:      "pulumi-cli/1 (9223372036854775807.9223372036854775807.9223372036854775807; linux)",
			wantStored:     "",
			wantJournalVer: 0,
		},
		{
			name:           "a carriage return in the version stores no version",
			userAgent:      "pulumi-cli/1 (3.2\r68.0; linux)",
			wantStored:     "",
			wantJournalVer: 0,
		},
		{
			name:           "a release version is stored",
			userAgent:      "pulumi-cli/1 (3.268.0; linux)",
			wantStored:     "3.268.0",
			wantJournalVer: 2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkStartStoresCLIVersion(t, tc.userAgent, tc.wantStored, tc.wantJournalVer)
		})
	}
}

// checkStartStoresCLIVersion starts one update with userAgent and checks that
// the start answers wantJournalVer and stores wantStored.
func checkStartStoresCLIVersion(t *testing.T, userAgent, wantStored string, wantJournalVer int) {
	t.Helper()

	f := newUpdateFixture(t, allowAll())

	status, body := f.doUpdate(t, accessRequest(http.MethodPost, "/api/stacks/acme/web/prod/update", `{}`))
	if status != http.StatusOK {
		t.Fatalf("create answers %d, want %d (%s)", status, http.StatusOK, body)
	}

	var created struct {
		UpdateID string `json:"updateID"`
	}

	if err := json.Unmarshal([]byte(body), &created); err != nil || created.UpdateID == "" {
		t.Fatalf("create answers %q, want an update ID: %v", body, err)
	}

	id := stack.UpdateID(created.UpdateID)
	paths := mintedPaths(id)

	status, body = f.doUpdate(t, updateRequest{
		Method:    http.MethodPost,
		Target:    paths.Start,
		Access:    "test-token",
		Lease:     "",
		Body:      `{"journalVersion":2}`,
		UserAgent: userAgent,
	})
	if status != http.StatusOK {
		t.Fatalf("start answers %d, want %d (%s)", status, http.StatusOK, body)
	}

	var started struct {
		JournalVersion *int `json:"journalVersion"`
	}

	if err := json.Unmarshal([]byte(body), &started); err != nil {
		t.Fatalf("decode start: %v (%s)", err, body)
	}

	if started.JournalVersion == nil {
		t.Error("start did not return journalVersion")
	} else if *started.JournalVersion != wantJournalVer {
		t.Errorf("start answers journalVersion %d, want %d", *started.JournalVersion, wantJournalVer)
	}

	u, err := f.updates.Get(t.Context(), f.ref, id)
	if err != nil {
		t.Fatalf("get update: %v", err)
	}

	if u.CLIVersion != wantStored {
		t.Fatalf("stored CLI version = %q, want %q", u.CLIVersion, wantStored)
	}
}
