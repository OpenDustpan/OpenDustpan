//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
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
// range, each mutating update start answers a nonzero journalVersion and the
// server accepts at least one journal batch. A preview start answers 0, so the
// check leaves previews out. For a CLI outside the range,
// each start answers 0 and the server accepts no batch.
func checkJournalingOn(t *testing.T, env *e2e.Env, cliVersion string) {
	t.Helper()

	got := countJournalOn(t, env)
	if got.starts == 0 {
		t.Fatal("no update start answered journalVersion")
	}

	if inVerifiedJournalRange(t, cliVersion) {
		if got.mutating == 0 || got.mutatingNonzero != got.mutating || got.batches == 0 {
			t.Fatalf("in range: starts=%d nonzero=%d mutating=%d mutatingNonzero=%d batches=%d",
				got.starts, got.nonzero, got.mutating, got.mutatingNonzero, got.batches)
		}

		return
	}

	if got.nonzero != 0 || got.batches != 0 {
		t.Fatalf("CLI %s is outside the verified range: %+v, want 0 and no batch", cliVersion, got)
	}
}

// journalOnCounts holds what the on run showed: the update starts that
// answered journalVersion, the starts that answered a nonzero version and the
// accepted journal batches. The mutating counts leave out the starts of a
// preview, which answer 0.
type journalOnCounts struct {
	starts, nonzero, mutating, mutatingNonzero, batches int
}

// isUpdateCreatePath answers whether the path is the create route of an update
// kind: /api/stacks/{namespace}/{project}/{stack}/{kind}.
func isUpdateCreatePath(path string) bool {
	rest, ok := strings.CutPrefix(path, "/api/stacks/")
	if !ok {
		return false
	}

	parts := strings.Split(rest, "/")
	if len(parts) != 4 {
		return false
	}

	switch parts[3] {
	case "update", "preview", "refresh", "destroy":
		return true
	default:
		return false
	}
}

// previewUpdateIDs answers the update IDs that a create of kind preview
// or a create with the dryRun option returned.
func previewUpdateIDs(t *testing.T, entries []e2e.Entry) map[string]bool {
	t.Helper()

	ids := map[string]bool{}

	for i := range entries {
		if entries[i].Method != http.MethodPost || !isUpdateCreatePath(entries[i].Path) {
			continue
		}

		var request createRequestBody

		// A body that does not decode leaves DryRun false: only the route then
		// says that the create is a preview.
		if err := json.Unmarshal([]byte(entries[i].RequestBody), &request); err != nil {
			request.Options.DryRun = false
		}

		if !strings.HasSuffix(entries[i].Path, "/preview") && !request.Options.DryRun {
			continue
		}

		var created createResponseBody

		if err := json.Unmarshal([]byte(entries[i].ResponseBody), &created); err != nil || created.UpdateID == "" {
			continue
		}

		ids[created.UpdateID] = true
	}

	return ids
}

// createRequestBody is the part of an update create request that the check reads.
type createRequestBody struct {
	Options createRequestOptions `json:"options"`
}

// createRequestOptions holds the dryRun option of a create request.
type createRequestOptions struct {
	DryRun bool `json:"dryRun"`
}

// createResponseBody is the part of an update create answer that the check reads.
type createResponseBody struct {
	UpdateID string `json:"updateID"`
}

// add counts one update start. A start of a preview is in starts and nonzero
// only.
func (c *journalOnCounts) add(t *testing.T, entry *e2e.Entry, previews map[string]bool) {
	t.Helper()

	c.starts++

	nonzero := journalVersionOf(t, entry.ResponseBody) != 0
	if nonzero {
		c.nonzero++
	}

	_, id, _ := strings.Cut(entry.Path, "/update/")
	if previews[id] {
		return
	}

	c.mutating++

	if nonzero {
		c.mutatingNonzero++
	}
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

// checkSavedThroughCheckpoints proves what a person with a CLI outside the
// verified range gets. Each update start answers journalVersion 0, the CLI
// saves checkpoints and sends no journal batch, and the server stored the end
// of the update: the next update finds nothing to change.
func checkSavedThroughCheckpoints(ctx context.Context, t *testing.T, env *e2e.Env, cliVersion string) {
	t.Helper()

	env.Step(ctx, t, step("up with no changes", nil, "up", "--yes", "--non-interactive", "--expect-no-changes"))
	checkJournalingOn(t, env, cliVersion)
	checkCheckpointsOnly(t, env, cliVersion)
}

// checkCheckpointsOnly proves that a CLI outside the verified range sent no
// journal batch, also none that the server refused, and that the server
// accepted a checkpoint.
func checkCheckpointsOnly(t *testing.T, env *e2e.Env, cliVersion string) {
	t.Helper()

	entries := env.Recorder.Entries()

	for i := range entries {
		if entries[i].Method == http.MethodPatch && strings.HasSuffix(entries[i].Path, "/journalentries") {
			t.Fatalf("CLI %s is outside the verified range and sent a journal batch, answered %d",
				cliVersion, entries[i].Status)
		}
	}

	saved := slices.ContainsFunc(entries, func(entry e2e.Entry) bool {
		return entry.Method == http.MethodPatch && strings.Contains(entry.Path, "/checkpoint") &&
			entry.Status == http.StatusOK
	})
	if !saved {
		t.Fatalf("CLI %s is outside the verified range, and the server accepted no checkpoint", cliVersion)
	}
}

// countJournalOn counts what the recorder holds for the on run.
func countJournalOn(t *testing.T, env *e2e.Env) journalOnCounts {
	t.Helper()

	var got journalOnCounts

	entries := env.Recorder.Entries()

	previews := previewUpdateIDs(t, entries)

	for i := range entries {
		if isJournalVersionStart(&entries[i]) {
			got.add(t, &entries[i], previews)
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
