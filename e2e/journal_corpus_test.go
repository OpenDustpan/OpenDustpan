//go:build e2e

package e2e_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	pulumiapi "opendustpan.org/opendustpan/internal/api/pulumi"
	"opendustpan.org/opendustpan/pkg/stack/replayertest"
)

const (
	// journalCorpusEnv is the variable that, set to 1, makes the suite record
	// the journal corpus again.
	journalCorpusEnv = "E2E_JOURNAL_CORPUS_UPDATE"
	// journalCorpusDir holds the recorded cases.
	journalCorpusDir = "../internal/pulumijournal/testdata/corpus"
	// journalCorpusProgramDir holds the provider and the extension program.
	journalCorpusProgramDir = "testdata/journalcorpus"
	// journalCorpusServer replaces the address of the test server.
	journalCorpusServer = "https://dustpan.example"
	// maxCorpusBatch is the largest batch that the recorder reads.
	maxCorpusBatch = 16 << 20
)

var (
	// errCorpusLeak is the error of a file that holds data of the machine.
	errCorpusLeak = errors.New("the recorded file holds data of this machine")
	// errCorpusSequence is the error of batches that the CLI sent two times or
	// that the server refused.
	errCorpusSequence = errors.New("the entries of the batches are not in one sequence")
)

// machineRoots are the usual directories at the root of a machine.
const machineRoots = `/(Users|Volumes|build|data|etc|github|home|lib|lib64|mnt|nix|opt|private|root|run|srv|tmp|usr|var|workspace)/`

// machinePattern finds a directory of a machine, also after a scheme with no
// host or a line break in JSON, a URL with a host, the name localhost, and an
// IPv4 address.
var machinePattern = regexp.MustCompile(
	`(^|[^A-Za-z0-9+/]|\\[nrt])` + machineRoots + `|://` + machineRoots +
		`|\b[a-z][a-z0-9+.-]*://[^/"\\\s]+|\blocalhost\b|\b\d{1,3}(\.\d{1,3}){3}\b`,
)

// outsideCorpusPattern finds the directory of a source file outside the project,
// for example a file of the Python installation in a stack trace.
var outsideCorpusPattern = regexp.MustCompile(`project:///\.\./[^"#]*/`)

// updateStartPattern matches the path that starts an update.
var updateStartPattern = regexp.MustCompile(`^/api/stacks/[^/]+/[^/]+/[^/]+/(update|refresh|destroy)/[^/]+$`)

// cliReleasePattern finds the release in the User-Agent of the Pulumi CLI.
var cliReleasePattern = regexp.MustCompile(`\(v\d+\.\d+\.\d+`)

// TestRecordJournalCorpus records the journal corpus with each Pulumi CLI of
// the matrix. It runs only on request, because it writes files of the
// repository: see the target journal-corpus of the Makefile.
//
// Each case runs two times from the same commands: on a server with journaling
// on, which gives the start state and the journal batches, and on a server with
// journaling off, which gives the export that the replay must build.
func TestRecordJournalCorpus(t *testing.T) {
	t.Parallel()

	if os.Getenv(journalCorpusEnv) != "1" {
		t.Skip("set " + journalCorpusEnv + "=1 to record the journal corpus")
	}

	fetcher := sharedFetcher(t)

	extension, err := os.ReadFile(filepath.Join(journalCorpusProgramDir, "extension.py"))
	if err != nil {
		t.Fatalf("read the extension program: %v", err)
	}

	for _, label := range e2e.Pulumi().Versions() {
		t.Run(label, func(t *testing.T) {
			t.Parallel()

			cli := installShareCLI(t, fetcher, e2e.Pulumi(), label)

			yaml, err := fetcher.YAMLPlugin(t.Context(), cli)
			if err != nil {
				t.Fatalf("fetch the YAML plugin: %v", err)
			}

			venv := t.TempDir()
			migrationPipInstall(t, venv, cli.Version)

			onCLI, offCLI := cli, cli
			onCLI.Label += "-corpus-on"
			offCLI.Label += "-corpus-off"

			on := newCorpusSide(t, e2e.NewEnv(t.Context(), t, onCLI, e2e.StoreSQLite), venv, yaml)
			off := newCorpusSide(t, e2e.NewEnvWithJournalingOff(t.Context(), t, offCLI, e2e.StoreSQLite), venv, yaml)

			cases := corpusCases(string(extension))
			for _, c := range cases {
				t.Run(c.name, func(t *testing.T) { recordCorpusCase(t, on, off, c) })
			}

			removeOldCorpusCases(t, cli.Version, cases)
		})
	}
}

// corpusSide is one of the two servers of a recording, with its CLI.
type corpusSide struct {
	env *e2e.Env
	// vars holds the environment of each command.
	vars   []string
	cloud  string
	marker string
	// secrets are the texts that no recorded file may hold.
	secrets []string

	mu      sync.Mutex
	base    string
	batches [][]byte
	err     error
}

// newCorpusSide installs the plugins of the corpus for the CLI of env and
// signs in.
func newCorpusSide(t *testing.T, env *e2e.Env, venv, yaml string) *corpusSide {
	t.Helper()

	provider, err := filepath.Abs(filepath.Join(journalCorpusProgramDir, "provider.py"))
	if err != nil {
		t.Fatalf("find the provider: %v", err)
	}

	bin := filepath.Join(venv, "venv", "bin")
	plugin := filepath.Join(env.Home(), ".pulumi", "plugins", "resource-corpus-v1.0.0")

	if err := os.MkdirAll(plugin, 0o700); err != nil {
		t.Fatalf("make the plugin directory: %v", err)
	}

	script := "#!/bin/sh\nexec '" + filepath.Join(bin, "python3") + "' -B '" + provider + "' \"$@\"\n"

	program := filepath.Join(plugin, "pulumi-resource-corpus")
	env.WriteFile(t, program, script)

	if err := os.Chmod(program, executableMode); err != nil {
		t.Fatalf("make the plugin executable: %v", err)
	}

	s := &corpusSide{
		env: env, cloud: filepath.Join(env.Home(), "cloud"), marker: filepath.Join(env.Home(), "marker"),
		vars: nil, secrets: machineTexts(t, env), mu: sync.Mutex{}, base: "", batches: nil, err: nil,
	}
	path := []string{bin, env.Install().Dir, os.Getenv("PATH")}
	s.vars = []string{
		"PATH=" + strings.Join(path, string(os.PathListSeparator)),
		"CORPUS_CLOUD=" + s.cloud,
		"CORPUS_MARKER=" + s.marker,
	}

	env.Recorder.BeforeRequest(s.observe)

	ctx := t.Context()
	if yaml != "" {
		s.step(ctx, t, corpusCommand("", "plugin", "install", "language", "yaml", e2e.YAMLPluginVersion,
			"--exact", "--file", yaml))
	}

	return s
}

// machineTexts returns the texts of this machine and of env that must not be
// in a recorded file.
func machineTexts(t *testing.T, env *e2e.Env) []string {
	t.Helper()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("read the home directory: %v", err)
	}

	host, err := os.Hostname()
	if err != nil {
		t.Fatalf("read the host name: %v", err)
	}

	checkout, err := filepath.Abs("..")
	if err != nil {
		t.Fatalf("read the checkout directory: %v", err)
	}

	texts := []string{
		env.TokenA(), env.URL, env.Host(), env.Home(), env.ProjectDir(), os.TempDir(),
		"127.0.0.1", home, host, checkout,
	}

	return slices.DeleteFunc(texts, func(s string) bool { return s == "" })
}

// observe keeps the state of the stack at the start of an update and the body of
// each journal batch. One command can save a state first and then start its
// update, so the state before the command can be another one. It also gives a CLI that is
// newer than the verified range the newest verified release in its User-Agent:
// the corpus of a release comes before the server accepts its journal.
func (s *corpusSide) observe(req *http.Request) {
	newest := pulumiapi.VerifiedJournalCLIRange().Newest
	agent := req.Header.Get("User-Agent")

	if release := cliReleasePattern.FindString(agent); release != "" {
		if older, err := e2e.VersionAtLeast(newest, strings.TrimPrefix(release, "(v")); err == nil && !older {
			req.Header.Set("User-Agent", strings.Replace(agent, release, "(v"+newest, 1))
		}
	}

	if req.Method == http.MethodPost && updateStartPattern.MatchString(req.URL.Path) {
		base, err := s.exportNow(req.Context())

		s.mu.Lock()
		defer s.mu.Unlock()

		s.base, s.err = base, errors.Join(s.err, err)

		return
	}

	if !strings.HasSuffix(req.URL.Path, "/journalentries") {
		return
	}

	raw, err := io.ReadAll(io.LimitReader(req.Body, maxCorpusBatch))
	req.Body = io.NopCloser(bytes.NewReader(raw))

	if err == nil {
		raw, err = plainCorpusBatch(raw)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.err = errors.Join(s.err, err)
	s.batches = append(s.batches, raw)
}

// plainCorpusBatch returns the body of a batch without its gzip layer.
func plainCorpusBatch(raw []byte) ([]byte, error) {
	if !bytes.HasPrefix(raw, []byte{0x1f, 0x8b}) {
		return raw, nil
	}

	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("open the batch: %w", err)
	}

	plain, err := io.ReadAll(io.LimitReader(zr, maxCorpusBatch))
	if err != nil {
		return nil, fmt.Errorf("read the batch: %w", err)
	}

	return plain, nil
}

// take returns the batches since the last call and the state at the start of
// their update.
func (s *corpusSide) take(t *testing.T) (string, [][]byte) {
	t.Helper()

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.err != nil {
		t.Fatalf("read an update: %v", s.err)
	}

	base, batches := s.base, s.batches
	s.base, s.batches = "", nil

	return base, batches
}

// step runs one command.
func (s *corpusSide) step(ctx context.Context, t *testing.T, run corpusRun) {
	t.Helper()

	s.env.Step(ctx, t, e2e.StepSpec{
		Check: nil, Name: run.args[0], Args: append(slices.Clone(run.args), "--non-interactive"), Env: s.vars,
		Stdin: "", Fail: run.fail, Redact: false,
	})
}

// run makes the files of run and runs its command.
func (s *corpusSide) run(ctx context.Context, t *testing.T, run corpusRun) {
	t.Helper()

	s.env.WriteFile(t, s.cloud, strings.Join(run.cloud, "\n"))

	switch {
	case run.python:
		writeMigrationProgram(t, s.env, run.program)
		s.env.WritePulumiProject(t, "name: corpus\nruntime: python\n")
	case run.program != "":
		s.env.WritePulumiProject(t, run.program)
	default:
	}

	if run.edit != nil {
		edited, err := editedCorpusExport(s.export(ctx, t), run.edit)
		if err != nil {
			t.Fatalf("edit the state: %v", err)
		}

		file := filepath.Join(s.env.Home(), "edited.json")
		s.env.WriteFile(t, file, edited)
		run.args = append(slices.Clone(run.args), "--file", file)
	}

	if !run.kill {
		s.step(ctx, t, run)

		return
	}

	if err := os.Remove(s.marker); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("remove the marker: %v", err)
	}

	s.env.KillAtMarker(ctx, t, e2e.KillSpec{
		Name: "killed " + run.args[0], Args: append(slices.Clone(run.args), "--non-interactive"),
		Env: s.vars, Marker: s.marker,
	})
	s.step(ctx, t, corpusCommand("", "cancel", "--yes"))
}

// corpusStack is the stack of each case.
const corpusStack = e2e.Namespace + "/corpus/dev"

// exportNow returns the state of the stack as the server answers it.
func (s *corpusSide) exportNow(ctx context.Context) (string, error) {
	status, body, err := s.env.APIStatus(ctx, http.MethodGet, "/api/stacks/"+corpusStack+"/export", "")
	if err != nil {
		return "", fmt.Errorf("export the stack: %w", err)
	}

	if status != http.StatusOK {
		return "", fmt.Errorf("%w: the export answers %d", errUnexpected, status)
	}

	return body, nil
}

// export returns the state of the stack and fails the test on an error.
func (s *corpusSide) export(ctx context.Context, t *testing.T) string {
	t.Helper()

	body, err := s.exportNow(ctx)
	if err != nil {
		t.Fatal(err)
	}

	return body
}

// recorded holds what one side gives for a case.
type recorded struct {
	base    string
	export  string
	batches [][]byte
}

// record runs c on a new stack and removes the stack.
func (s *corpusSide) record(t *testing.T, c corpusCase) recorded {
	t.Helper()

	ctx := t.Context()

	s.env.WritePulumiProject(t, corpusProgram())
	s.step(ctx, t, corpusCommand("", "stack", "init", corpusStack))

	for _, run := range c.setup {
		s.run(ctx, t, run)
	}

	s.take(t)
	s.run(ctx, t, c.update)

	base, batches := s.take(t)
	out := recorded{base: base, export: s.export(ctx, t), batches: batches}

	s.step(ctx, t, corpusCommand("", "stack", "rm", corpusStack, "--force", "--yes"))

	return out
}

// recordCorpusCase records c and writes its files.
func recordCorpusCase(t *testing.T, on, off *corpusSide, c corpusCase) {
	t.Helper()

	release := on.env.Install().Version

	if !corpusCaseRuns(t, release, c) {
		t.Skipf("pulumi %s cannot run this case: it needs %s", release, c.since)
	}

	journaled, checkpointed := on.record(t, c), off.record(t, c)

	if t.Failed() {
		t.Fatal("a command failed: the files of the case stay as they were")
	}

	if len(journaled.batches) == 0 || len(checkpointed.batches) != 0 {
		t.Fatalf(
			"got %d batches with journaling on and %d with it off",
			len(journaled.batches),
			len(checkpointed.batches),
		)
	}

	if err := checkCorpusSequence(journaled.batches); err != nil {
		t.Fatal(err)
	}

	const otherBase = "the start state with journaling off"

	files := map[string]string{
		"base.json": corpusBase(t, journaled.base), "export.json": checkpointed.export,
		otherBase: corpusBase(t, checkpointed.base),
	}
	for i, batch := range journaled.batches {
		files[fmt.Sprintf("batch-%04d.json", i+1)] = string(batch)
	}

	for name, content := range files {
		clean, err := cleanCorpusFile(
			content, []string{on.env.URL, off.env.URL}, slices.Concat(on.secrets, off.secrets),
		)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		files[name] = clean
	}

	// Both sides must start from the same state. If not, the two results differ
	// for another reason than the journal.
	replayertest.Equal(t, "the start state with journaling on",
		corpusDocument(files["base.json"]), corpusDocument(files[otherBase]))
	delete(files, otherBase)

	writeCorpusCase(t, corpusCaseDir(release, c.name), files)
}

// corpusDocument returns the export that holds deployment.
func corpusDocument(deployment string) []byte {
	return []byte(`{"deployment":` + deployment + `}`)
}

// checkCorpusSequence refuses batches whose entries do not have each sequence
// number from 1 one time. The recorder sees a batch before the server answers,
// so a batch that the server refused, or that the CLI sent again, shows here.
func checkCorpusSequence(batches [][]byte) error {
	var got []int

	for i, batch := range batches {
		var doc struct {
			Entries []map[string]json.RawMessage `json:"entries"`
		}

		if err := json.Unmarshal(batch, &doc); err != nil {
			return fmt.Errorf("decode batch %d: %w", i+1, err)
		}

		for _, entry := range doc.Entries {
			id, err := strconv.Atoi(string(entry["sequenceID"]))
			if err != nil {
				return fmt.Errorf("read a sequence number of batch %d: %w", i+1, err)
			}

			got = append(got, id)
		}
	}

	slices.Sort(got)

	for i, id := range got {
		if id != i+1 {
			return fmt.Errorf("%w: found %d in place of %d", errCorpusSequence, id, i+1)
		}
	}

	return nil
}

// corpusCaseRuns reports whether release can run the case c.
func corpusCaseRuns(t *testing.T, release string, c corpusCase) bool {
	t.Helper()

	if c.since == "" {
		return true
	}

	ok, err := e2e.VersionAtLeast(release, c.since)
	if err != nil {
		t.Fatalf("compare the CLI version: %v", err)
	}

	return ok
}

// corpusCaseDir returns the directory of a case of a release.
func corpusCaseDir(release, name string) string {
	return filepath.Join(journalCorpusDir, "v"+strings.TrimPrefix(release, "v")+"-"+name)
}

// removeOldCorpusCases removes the cases of release that the recorder does not
// record now, for example after a new name of a case. A failed recording removes
// nothing.
func removeOldCorpusCases(t *testing.T, release string, cases []corpusCase) {
	t.Helper()

	if t.Failed() {
		return
	}

	found, err := filepath.Glob(corpusCaseDir(release, "*"))
	if err != nil {
		t.Fatalf("list the cases: %v", err)
	}

	for _, dir := range oldCorpusCases(t, found, release, cases) {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatalf("remove an old case: %v", err)
		}
	}
}

// oldCorpusCases returns the directories of found that hold no case of cases
// that release can run.
func oldCorpusCases(t *testing.T, found []string, release string, cases []corpusCase) []string {
	t.Helper()

	return slices.DeleteFunc(slices.Clone(found), func(dir string) bool {
		return slices.ContainsFunc(cases, func(c corpusCase) bool {
			return dir == corpusCaseDir(release, c.name) && corpusCaseRuns(t, release, c)
		})
	})
}

// writeCorpusCase replaces the files of the directory dir. It writes a new
// directory first, so an interrupt leaves no case with a part of its files. It
// removes the old files last, and puts them back if the move fails.
func writeCorpusCase(t *testing.T, dir string, files map[string]string) {
	t.Helper()

	// Both directories are beside the corpus, so a test never reads a part of them.
	beside := filepath.Dir(filepath.Dir(dir))
	fresh := filepath.Join(beside, "new-"+filepath.Base(dir))
	old := filepath.Join(beside, "old-"+filepath.Base(dir))

	remove := func() {
		if err := errors.Join(os.RemoveAll(fresh), os.RemoveAll(old)); err != nil {
			t.Errorf("remove the work directories: %v", err)
		}
	}

	remove()

	if err := os.Mkdir(fresh, 0o750); err != nil {
		t.Fatalf("make the directory: %v", err)
	}

	for name, content := range files {
		if err := os.WriteFile(filepath.Join(fresh, name), []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	if err := os.Rename(dir, old); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("move the old files: %v", err)
	}

	if err := os.Rename(fresh, dir); err != nil {
		t.Fatalf("move the new files: %v, put the old files back: %v", err, os.Rename(old, dir))
	}

	remove()
}

// corpusBase returns the deployment that the server gives to the replay. A
// stack with no state has a deployment with no resource.
func corpusBase(t *testing.T, export string) string {
	t.Helper()

	var doc struct {
		Deployment json.RawMessage `json:"deployment"`
	}

	if err := json.Unmarshal([]byte(export), &doc); err != nil {
		t.Fatalf("decode the base: %v", err)
	}

	if string(doc.Deployment) == "null" {
		return `{"resources":[]}`
	}

	return string(doc.Deployment)
}

// cleanCorpusFile replaces the address of the server and the directory of each
// source file outside the project in content. It refuses content that still
// holds one of the texts of this machine, or a text that looks like a directory
// or an address of any machine.
func cleanCorpusFile(content string, servers, refused []string) (string, error) {
	for _, server := range servers {
		content = strings.ReplaceAll(content, server, journalCorpusServer)
	}

	content = outsideCorpusPattern.ReplaceAllString(content, "project:///outside/")

	for i, text := range refused {
		if strings.Contains(content, text) {
			return "", fmt.Errorf("%w: text %d of the list", errCorpusLeak, i)
		}
	}

	for _, found := range machinePattern.FindAllString(content, -1) {
		if found != journalCorpusServer {
			return "", fmt.Errorf("%w: a directory or an address", errCorpusLeak)
		}
	}

	return strings.TrimSpace(content) + "\n", nil
}

// TestCheckCorpusSequence checks that the recorder refuses a batch that the CLI
// sent again, and a gap.
func TestCheckCorpusSequence(t *testing.T) {
	t.Parallel()

	const first, second = `{"entries":[{"sequenceID":2},{"sequenceID":1}]}`, `{"entries":[{"sequenceID":3}]}`

	tests := map[string]struct {
		want    error
		batches []string
	}{
		"one sequence":   {want: nil, batches: []string{first, second}},
		"repeated batch": {want: errCorpusSequence, batches: []string{first, first, second}},
		"missing batch":  {want: errCorpusSequence, batches: []string{second}},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			batches := make([][]byte, 0, len(tc.batches))
			for _, b := range tc.batches {
				batches = append(batches, []byte(b))
			}

			if err := checkCorpusSequence(batches); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestCleanCorpusFile checks that the recorder replaces the address of the
// server and the directories outside the project, and refuses a file that still
// holds another text of the machine.
func TestCleanCorpusFile(t *testing.T) {
	t.Parallel()

	const home, server = "/home/person", "http://127.0.0.1:4321"

	servers, refused := []string{server}, []string{home, "127.0.0.1"}

	got, err := cleanCorpusFile(
		`{"url":"`+server+`","at":"project:///../..`+home+`/lib/stack.py#7","own":"project:///main.py#1"}`,
		servers, refused,
	)
	if err != nil {
		t.Fatalf("clean the file: %v", err)
	}

	want := `{"url":"` + journalCorpusServer + `","at":"project:///outside/stack.py#7","own":"project:///main.py#1"}` + "\n"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}

	for _, leak := range []string{
		home + "/file", "http://127.0.0.1:9999", "http://localhost:4321", "http://192.0.2.7:80", "192.0.2.7",
		"/usr/local/lib/file.py", "/opt/build/person/src", "https://dustpan.example.org/x",
		"project:///home/other/x.py", "file:///usr/lib/x.py", "at=/home/other/x", `one\n/home/other/x`, "/nix/store/x",
		"localhost:4321", "ftp://files.example/x",
	} {
		if _, err := cleanCorpusFile(`{"text":"`+leak+`"}`, servers, refused); !errors.Is(err, errCorpusLeak) {
			t.Errorf("%s: err = %v, want errCorpusLeak", leak, err)
		}
	}
}

// TestRecordedCorpusHoldsNoMachineData checks the recorded files of the
// repository with the rules of the recorder, so a wider rule also covers the
// files from before it.
func TestRecordedCorpusHoldsNoMachineData(t *testing.T) {
	t.Parallel()

	corpus := os.DirFS(journalCorpusDir)

	files, err := fs.Glob(corpus, "v*/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("found %d recorded files: %v", len(files), err)
	}

	for _, name := range files {
		content, err := fs.ReadFile(corpus, name)
		if err != nil {
			t.Fatalf("read a recorded file: %v", err)
		}

		if _, err := cleanCorpusFile(string(content), nil, nil); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestOldCorpusCases checks that a new recording removes a case with a name that
// is gone, and one that the release cannot run.
func TestOldCorpusCases(t *testing.T) {
	t.Parallel()

	const release = "3.250.0"

	cases := []corpusCase{
		{name: "kept", since: "", setup: nil, update: corpusUp("")},
		{name: "newer", since: "3.254.0", setup: nil, update: corpusUp("")},
	}
	found := []string{
		corpusCaseDir(release, "kept"), corpusCaseDir(release, "newer"), corpusCaseDir(release, "renamed"),
	}

	if got := oldCorpusCases(t, found, release, cases); !slices.Equal(got, found[1:]) {
		t.Errorf("old cases = %q, want %q", got, found[1:])
	}
}

// TestWriteCorpusCase checks that a write replaces all files of a case and
// leaves nothing beside the corpus.
func TestWriteCorpusCase(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	dir := filepath.Join(root, "corpus", "v1.0.0-case")

	if err := os.Mkdir(filepath.Dir(dir), 0o750); err != nil {
		t.Fatalf("make the corpus: %v", err)
	}

	writeCorpusCase(t, dir, map[string]string{"a.json": "1", "b.json": "1"})
	writeCorpusCase(t, dir, map[string]string{"a.json": "2"})

	var got []string

	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			got = append(got, path)
		}

		return err
	})
	if err != nil {
		t.Fatalf("list the files: %v", err)
	}

	if want := []string{filepath.Join(dir, "a.json")}; !slices.Equal(got, want) {
		t.Errorf("files = %q, want %q", got, want)
	}
}
