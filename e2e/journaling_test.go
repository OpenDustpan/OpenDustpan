//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	pulumiapi "opendustpan.org/opendustpan/internal/api/pulumi"
)

// TestPulumiJournalingBothModes runs each supported Pulumi CLI version with
// journaling on and with it off. Both runs do the same up and give the same
// normalized stack export. A difference fails the step. The off server runs
// with DUSTPAN_DISABLE_PULUMI_JOURNALING=true and answers journalVersion 0
// at each update start, so the CLI saves checkpoints.
func TestPulumiJournalingBothModes(t *testing.T) {
	t.Parallel()

	fetcher := sharedFetcher(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	pulumiVersions := e2e.Pulumi().Versions()
	if len(pulumiVersions) == 0 {
		t.Fatal("the Pulumi tool needs at least one version in its matrix")
	}

	for _, label := range pulumiVersions {
		t.Run(label, func(t *testing.T) {
			t.Parallel()

			installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
			defer cancel()

			pulumiCLI, err := fetcher.Install(installCtx, e2e.Pulumi(), label)
			if err != nil {
				t.Fatalf("install pulumi %s: %v", label, err)
			}

			for _, db := range databases {
				t.Run(string(db), func(t *testing.T) {
					t.Parallel()
					runPulumiJournalingBothModes(t, pulumiCLI, db)
				})
			}
		})
	}
}

// runPulumiJournalingBothModes runs one Pulumi CLI with journaling on and
// with it off on fresh servers and compares the normalized stack exports.
func runPulumiJournalingBothModes(t *testing.T, pulumiCLI e2e.Install, store e2e.Store) {
	t.Helper()

	if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
	}

	ctx := t.Context()

	onCLI := pulumiCLI
	onCLI.Label += "-journaling-on"

	offCLI := pulumiCLI
	offCLI.Label += "-journaling-off"

	t.Logf("pulumi %s on %s with journaling on and off", pulumiCLI.Version, store)

	onEnv := e2e.NewEnv(ctx, t, onCLI, store)
	offEnv := e2e.NewEnvWithJournalingOff(ctx, t, offCLI, store)

	onExport := pairedUp(ctx, t, onEnv)
	offExport := pairedUp(ctx, t, offEnv)

	onCanonical, offCanonical := canonicalExport(t, onExport), canonicalExport(t, offExport)
	if onCanonical != offCanonical {
		t.Errorf(
			"stack export with journaling on differs from stack export with it off:\non=%s\noff=%s",
			clipCanonical(onCanonical),
			clipCanonical(offCanonical),
		)
	}

	checkJournalingOn(t, onEnv, pulumiCLI.Version)
	checkJournalingOffAnswersZero(t, offEnv)
	checkNoJournalBatches(t, offEnv)
}

// checkJournalingOn proves the gate of the on run. For a CLI in the verified
// range, an update start answers a nonzero journalVersion and the server
// accepts at least one journal batch. A preview start answers 0, so the check
// does not need each start to answer nonzero. For a CLI outside the range,
// each start answers 0 and the server accepts no batch.
func checkJournalingOn(t *testing.T, env *e2e.Env, cliVersion string) {
	t.Helper()

	got := countJournalOn(t, env)
	if got.starts == 0 {
		t.Fatal("no update start answered journalVersion")
	}

	if inVerifiedJournalRange(t, cliVersion) {
		if got.nonzero == 0 || got.batches == 0 {
			t.Fatalf("CLI %s is in the verified range: %+v, want journaling on", cliVersion, got)
		}

		return
	}

	if got.nonzero != 0 || got.batches != 0 {
		t.Fatalf("CLI %s is outside the verified range: %+v, want 0 and no batch", cliVersion, got)
	}
}

// journalOnCounts holds what the on run showed: the update starts that
// answered journalVersion, the starts that answered a nonzero version and the
// accepted journal batches.
type journalOnCounts struct {
	starts, nonzero, batches int
}

// inVerifiedJournalRange answers whether the CLI version is inside the range
// that the journaling gate lets through.
func inVerifiedJournalRange(t *testing.T, cliVersion string) bool {
	t.Helper()

	verified := pulumiapi.VerifiedJournalCLIRange()

	belowNewest, err := e2e.VersionAtLeast(verified.Newest, cliVersion)
	if err != nil {
		t.Fatalf("compare the CLI version: %v", err)
	}

	aboveOldest, err := e2e.VersionAtLeast(cliVersion, verified.Oldest)
	if err != nil {
		t.Fatalf("compare the CLI version: %v", err)
	}

	return belowNewest && aboveOldest
}

// countJournalOn counts what the recorder holds for the on run.
func countJournalOn(t *testing.T, env *e2e.Env) journalOnCounts {
	t.Helper()

	var got journalOnCounts

	entries := env.Recorder.Entries()

	for i := range entries {
		if isJournalVersionStart(&entries[i]) {
			got.starts++

			if journalVersionOf(t, entries[i].ResponseBody) != 0 {
				got.nonzero++
			}
		}

		if isAcceptedJournalBatch(&entries[i]) {
			got.batches++
		}
	}

	return got
}

// checkJournalingOffAnswersZero proves the off run answered journalVersion 0
// at each update start, so the CLI saved checkpoints. It fails when no start
// answered or when a start answered another version.
func checkJournalingOffAnswersZero(t *testing.T, env *e2e.Env) {
	t.Helper()

	entries := env.Recorder.Entries()

	starts := 0

	for i := range entries {
		if !isJournalVersionStart(&entries[i]) {
			continue
		}

		if version := journalVersionOf(t, entries[i].ResponseBody); version != 0 {
			t.Fatalf("update start answers journalVersion %d, want 0", version)
		}

		starts++
	}

	if starts == 0 {
		t.Fatal("no update start answered journalVersion")
	}
}

// isJournalVersionStart answers whether entry is an update start that names
// a journal version.
func isJournalVersionStart(entry *e2e.Entry) bool {
	if entry.Method != http.MethodPost || entry.Status != http.StatusOK {
		return false
	}

	_, after, ok := strings.Cut(entry.Path, "/update/")
	if !ok || after == "" || strings.Contains(after, "/") {
		return false
	}

	return strings.Contains(entry.ResponseBody, "journalVersion")
}

// journalVersionOf answers the journal version in an update start body.
func journalVersionOf(t *testing.T, body string) int {
	t.Helper()

	var started struct {
		JournalVersion *int `json:"journalVersion"`
	}

	if err := json.Unmarshal([]byte(body), &started); err != nil {
		t.Fatalf("decode update start: %v", err)
	}

	if started.JournalVersion == nil {
		t.Fatal("update start answers no journalVersion")
	}

	return *started.JournalVersion
}

// checkNoJournalBatches proves the off run sent no journal batch that the
// server accepted. With journaling off the CLI saves checkpoints.
func checkNoJournalBatches(t *testing.T, env *e2e.Env) {
	t.Helper()

	entries := env.Recorder.Entries()

	for i := range entries {
		if isAcceptedJournalBatch(&entries[i]) {
			t.Fatal("journal batch answered 200 with journaling off, want checkpoints")
		}
	}
}

// isAcceptedJournalBatch answers whether entry is a journal batch the server
// accepted.
func isAcceptedJournalBatch(entry *e2e.Entry) bool {
	return entry.Method == http.MethodPatch &&
		strings.HasSuffix(entry.Path, "/journalentries") &&
		entry.Status == http.StatusOK
}
