//go:build e2e && journalrecording

package e2e_test

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// TestPulumiJournalingOnOutputs reads a stack after a journal batch and
// before completion, then runs the read commands from the guide.
func TestPulumiJournalingOnOutputs(t *testing.T) {
	t.Parallel()

	cli := installShareCLI(t, sharedFetcher(t), e2e.Pulumi(), e2e.Pulumi().Single())
	eachShareStore(t, func(t *testing.T, db e2e.Store) {
		t.Helper()

		checkJournalOutputs(t, e2e.NewEnv(t.Context(), t, cli, db))
	})
}

type journalRead struct {
	body    string
	err     error
	status  int
	batches int
}

// checkJournalOutputs reads the unit just before the server sees the complete
// call. The CLI has sent its batches, but the new checkpoint cannot exist yet.
func checkJournalOutputs(t *testing.T, env *e2e.Env) {
	t.Helper()
	ctx := t.Context()
	const target = e2e.Namespace + "/" + e2e.Project + "/" + stackName

	const program = "name: " + e2e.Project + "\nruntime: yaml\noutputs:\n  generation: "
	id := makeSharingStack(t, env, stackName)
	path := sharingAPI + e2e.Namespace + "/units/" + id + "/outputs"
	get := shareCall{"read the checkpoint", env.TokenA(), http.MethodGet, path, "", http.StatusOK}

	env.WritePulumiProject(t, program+"first\n")
	env.Step(
		ctx,
		t,
		step("save the first output", nil, "up", "--yes", "--skip-preview", "--non-interactive", "--stack", target),
	)
	prior := shareAPI(t.Context(), t, env, get)
	during := observeJournalRead(env, path)
	defer env.Recorder.BeforeRequest(nil)

	env.WritePulumiProject(t, program+"second\n")
	env.Step(
		ctx,
		t,
		step("change the output", nil, "up", "--yes", "--skip-preview", "--non-interactive", "--stack", target),
	)

	verifyJournalRead(t, env, id, prior, get, during)
	checkJournalGuide(t, env, id)
}

func observeJournalRead(env *e2e.Env, path string) <-chan journalRead {
	start := acceptedJournalBatches(env.Recorder.Entries())
	during := make(chan journalRead, 1)
	var once sync.Once

	env.Recorder.BeforeRequest(func(req *http.Request) {
		if req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/complete") {
			return
		}
		once.Do(func() {
			count := acceptedJournalBatches(env.Recorder.Entries()) - start
			status, body, readErr := env.ServerAPIStatusAs(req.Context(), env.TokenA(), http.MethodGet, path, "")
			during <- journalRead{body: body, err: readErr, status: status, batches: count}
		})
	})
	return during
}

func verifyJournalRead(t *testing.T, env *e2e.Env, id, prior string, get shareCall, during <-chan journalRead) {
	t.Helper()

	select {
	case read := <-during:
		if read.err != nil || read.status != http.StatusOK || read.batches == 0 {
			t.Fatalf(
				"read during update: status %d, accepted batches %d, error %v",
				read.status,
				read.batches,
				read.err,
			)
		}
		pinned := checkJournalRead(t, read.body, id, journalOutput{value: "first", running: true})
		if old := checkJournalRead(t, prior, id, journalOutput{value: "first", running: false}); old != pinned {
			t.Fatalf("read %s, want prior state %s", pinned, old)
		}
		body := shareAPI(t.Context(), t, env, get)
		next := checkJournalRead(t, body, id, journalOutput{value: "second", running: false})
		if next == pinned {
			t.Fatalf("completed update still reports %s", pinned)
		}
	default:
		t.Fatal("no complete call for the journaled update")
	}
}

type journalOutput struct {
	value   string
	running bool
}

func checkJournalRead(t *testing.T, body, id string, want journalOutput) string {
	t.Helper()
	var reply struct {
		StateID       string `json:"stateId"` //nolint:tagliatelle // The API uses lower camel case.
		UpdateRunning *bool  `json:"updateRunning"`
	}
	err := json.Unmarshal([]byte(body), &reply)
	if err != nil || reply.UpdateRunning == nil {
		t.Fatalf("missing updateRunning in %s: %v", body, err)
	}
	if got := *reply.UpdateRunning; got != want.running {
		t.Fatalf("updateRunning = %t, want %t", got, want.running)
	}
	checkNeutralOutputs(
		t,
		body,
		neutralWant{
			tool:    "pulumi",
			unitID:  id,
			plain:   map[string]string{"generation": `"` + want.value + `"`},
			secrets: nil,
		},
	)
	return reply.StateID
}

// checkJournalGuide runs the commands of the guide for the checkpoint read.
func checkJournalGuide(t *testing.T, env *e2e.Env, id string) {
	t.Helper()
	page, err := os.ReadFile("../docs/guides/output-sharing.md")
	if err != nil {
		t.Fatalf("read output sharing guide: %v", err)
	}
	_, section, ok := strings.Cut(string(page), "### Read during a Pulumi update")
	if !ok {
		t.Fatal("missing journal read section")
	}
	_, block, ok := strings.Cut(section, "```sh\n")
	if !ok {
		t.Fatal("missing journal read commands")
	}
	block, _, _ = strings.Cut(block, "```")
	commands := strings.Split(strings.TrimSpace(strings.ReplaceAll(block, "\\\n", " ")), "\n")
	const commandCount = 2
	if len(commands) != commandCount {
		t.Fatalf("want two read commands, got %d", len(commands))
	}
	for i, command := range commands {
		cmd := strings.NewReplacer("https://dustpan.example.com", env.URL, "$UNIT_ID", id).Replace(command)
		body, status := runGuideCurlCommand(t, env, env.TokenA(), cmd)
		if status != http.StatusOK || !strings.Contains(body, id) {
			t.Fatalf("journal read command %d: status %d, want the stack ID", i, status)
		}
		if i == 1 {
			checkJournalRead(t, body, id, journalOutput{value: "second", running: false})
		}
	}
}
