//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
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

		verify := verifyCheckpointRead
		if inVerifiedJournalRange(t, cli.Version) {
			verify = verifyJournalRead
		}

		checkJournalOutputs(t, e2e.NewEnv(t.Context(), t, cli, db), verify)
	})
}

type journalRead struct {
	body    string
	err     error
	status  int
	batches int
}

// verifyRead checks the read before the update, the read during it and the read
// after it.
type verifyRead func(t *testing.T, id, prior, body string, during <-chan journalRead)

// checkJournalOutputs reads the unit just before the server sees the complete
// call. A CLI in the verified range has sent its batches, but the new checkpoint
// cannot exist yet. A CLI outside it saved the new state as a checkpoint.
func checkJournalOutputs(t *testing.T, env *e2e.Env, verify verifyRead) {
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

	verify(t, id, prior, shareAPI(ctx, t, env, get), during)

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

func verifyJournalRead(t *testing.T, id, prior, body string, during <-chan journalRead) {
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
		next := checkJournalRead(t, body, id, journalOutput{value: "second", running: false})
		if next == pinned {
			t.Fatalf("completed update still reports %s", pinned)
		}
	default:
		t.Fatal("no complete call for the journaled update")
	}
}

// verifyCheckpointRead checks the read of a CLI that sent no journal batch. The
// last checkpoint has the new output before the update completes.
func verifyCheckpointRead(t *testing.T, id, prior, body string, during <-chan journalRead) {
	t.Helper()

	select {
	case read := <-during:
		if read.err != nil || read.status != http.StatusOK || read.batches != 0 {
			t.Fatalf("read during update: status %d, accepted batches %d, error %v, want 200 and no batch",
				read.status, read.batches, read.err)
		}

		checkJournalRead(t, prior, id, journalOutput{value: "first", running: false})
		checkJournalRead(t, read.body, id, journalOutput{value: "second", running: true})
		checkJournalRead(t, body, id, journalOutput{value: "second", running: false})
	default:
		t.Fatal("no complete call for the update")
	}
}

type journalOutput struct {
	value   string
	running bool
}

func checkJournalRead(t *testing.T, body, id string, want journalOutput) string {
	t.Helper()
	var reply struct {
		neutralOutputs

		UpdateRunning *bool `json:"updateRunning"`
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
	commands := strings.Split(strings.TrimSpace(strings.ReplaceAll(block, "\\\n  ", "")), "\n")
	const base = "https://dustpan.example.com/api/dustpan/v1/namespaces/acme/units"
	const prefix = `printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -H @- `
	if len(commands) != 2 || commands[0] != prefix+base || commands[1] != prefix+`"`+base+`/$UNIT_ID/outputs"` {
		t.Fatal("expected the list units and read outputs commands in the guide")
	}
	units := env.URL + sharingAPI + e2e.Namespace + "/units"
	if !strings.Contains(journalGuideGET(t, env, units), id) {
		t.Fatal("the guide list command did not return the stack ID")
	}
	body := journalGuideGET(t, env, units+"/"+id+"/outputs")
	checkJournalRead(t, body, id, journalOutput{value: "second", running: false})
}

// journalGuideGET passes only the fixed command to the shell. The URL and
// personal token are data even if the server returns a special character.
func journalGuideGET(t *testing.T, env *e2e.Env, url string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "bash", "-c",
		`printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -H @- "$URL" -w '\n%{http_code}'`)
	cmd.Env = append(os.Environ(), "CURL_CA_BUNDLE="+env.CABundle(), "TOKEN="+env.TokenA(), "URL="+url)
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("read journal guide URL: %v", err)
	}
	body, ok := strings.CutSuffix(string(raw), "\n200")
	if !ok {
		t.Fatal("expected HTTP 200 from the journal guide command")
	}
	return body
}
