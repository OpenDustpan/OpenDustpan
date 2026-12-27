// Package replayertest holds the conformance suite of stack.JournalReplayer.
// Its input is a corpus of recorded updates: for each update, the base
// deployment, the stored journal batches and the stack export of the same
// program with journaling off.
package replayertest

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/stack"
)

// Case is one recorded update of the corpus: the base deployment that the
// server served, the stored batch bodies in arrival order, and the export
// taken with journaling off.
type Case struct {
	Name    string
	Base    []byte
	Batches [][]byte
	Export  []byte
}

// errBaseOpen is the error of the base opener that the suite makes fail.
var errBaseOpen = errors.New("replayertest: the base cannot be opened")

// errNoDeployment reports a recorded or replayed export with no deployment.
var errNoDeployment = errors.New("replayertest: the export holds no deployment")

// providerIDPattern matches the random IDs that the engine assigns, for
// example to the default provider on every run. Each run mints its own, so
// the comparison numbers them.
var providerIDPattern = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// Run runs the conformance suite on the replayers that newReplayer returns,
// one for each test. corpus holds one folder for each case: base.json, the
// batch files batch-0001.json, batch-0002.json and so on in arrival order,
// and export.json. overBound is an update whose replay passes one of the
// bounds of the replayer; its Export is not read.
func Run(t *testing.T, newReplayer func() stack.JournalReplayer, corpus fs.FS, overBound Case) {
	t.Helper()

	cases := LoadCorpus(t, corpus)

	t.Run("corpus", func(t *testing.T) {
		t.Parallel()

		for _, c := range cases {
			t.Run(c.Name, func(t *testing.T) {
				t.Parallel()

				testCorpusCase(t, newReplayer(), c)
			})
		}
	})

	first := cases[0]

	t.Run("closes each base reader", func(t *testing.T) {
		t.Parallel()

		testClosesBase(t, newReplayer(), first)
	})

	t.Run("no batches gives the base", func(t *testing.T) {
		t.Parallel()

		testNoBatches(t, newReplayer(), first)
	})

	t.Run("open error of the base", func(t *testing.T) {
		t.Parallel()

		testOpenError(t, newReplayer(), first)
	})

	t.Run("ended context", func(t *testing.T) {
		t.Parallel()

		testEndedContext(t, newReplayer(), first)
	})

	t.Run("batch that does not decode", func(t *testing.T) {
		t.Parallel()

		testBadBatch(t, newReplayer(), first)
	})

	t.Run("replay past a bound", func(t *testing.T) {
		t.Parallel()

		testOverBound(t, newReplayer(), overBound)
	})
}

// LoadCorpus reads every case folder of corpus, sorted by name. It fails the
// test when the corpus holds no case, or a case holds no batch.
func LoadCorpus(t *testing.T, corpus fs.FS) []Case {
	t.Helper()

	folders, err := fs.ReadDir(corpus, ".")
	if err != nil {
		t.Fatalf("read corpus: %v", err)
	}

	var cases []Case

	for _, folder := range folders {
		if folder.IsDir() {
			cases = append(cases, loadCase(t, corpus, folder.Name()))
		}
	}

	if len(cases) == 0 {
		t.Fatal("the corpus holds no case")
	}

	return cases
}

// loadCase reads the files of one case folder. The file order of the batch
// files is the arrival order.
func loadCase(t *testing.T, corpus fs.FS, dir string) Case {
	t.Helper()

	entries, err := fs.ReadDir(corpus, dir)
	if err != nil {
		t.Fatalf("list case %s: %v", dir, err)
	}

	var names []string

	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() && strings.HasPrefix(name, "batch-") && strings.HasSuffix(name, ".json") {
			names = append(names, name)
		}
	}

	if len(names) == 0 {
		t.Fatalf("case %s holds no batch", dir)
	}

	slices.Sort(names)

	batches := make([][]byte, 0, len(names))
	for _, name := range names {
		batches = append(batches, readFile(t, corpus, path.Join(dir, name)))
	}

	return Case{
		Name:    dir,
		Base:    readFile(t, corpus, path.Join(dir, "base.json")),
		Batches: batches,
		Export:  readFile(t, corpus, path.Join(dir, "export.json")),
	}
}

// readFile returns the body of one file of the corpus.
func readFile(t *testing.T, corpus fs.FS, name string) []byte {
	t.Helper()

	raw, err := fs.ReadFile(corpus, name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}

	return raw
}

// Normalize returns the canonical form of a checkpoint or a stack export. It
// leaves out only what differs between two runs of the same update, or between
// the two ways to save one state. The version and the list of the features count:
//
//   - the manifest and the times of a resource, also in a pending operation;
//   - an empty list of resources, and a property that depends on no resource.
//     The CLI reads each of them like a member that is absent.
//
// It writes one numbered marker for each provider-assigned ID, and it sorts the
// resources by URN: the checkpoint lists the resources in the order the engine
// completed them, and a replay lists them in journal order. Resources with one
// URN keep their order, because the engine reads them in that order.
func Normalize(raw []byte) (string, error) {
	var doc map[string]any

	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", fmt.Errorf("decode export: %w", err)
	}

	deployment, ok := doc["deployment"].(map[string]any)
	if !ok {
		return "", errNoDeployment
	}

	delete(deployment, "manifest")

	if resources, ok := deployment["resources"].([]any); ok {
		texts, err := normalizeResources(resources)
		if err != nil {
			return "", err
		}

		deployment["resources"] = texts

		if len(texts) == 0 {
			delete(deployment, "resources")
		}
	}

	if pending, ok := deployment["pending_operations"].([]any); ok {
		for _, v := range pending {
			if operation, ok := v.(map[string]any); ok {
				dropRunMembers(operation["resource"])
			}
		}
	}

	canonical, err := json.Marshal(doc, json.Deterministic(true))
	if err != nil {
		return "", fmt.Errorf("encode export: %w", err)
	}

	return numberProviderIDs(string(canonical)), nil
}

// numberProviderIDs replaces each provider-assigned ID in text with a marker
// that holds its number, in the order in which the IDs first occur. So a
// reference to a wrong provider still differs.
func numberProviderIDs(text string) string {
	numbers := map[string]int{}

	return providerIDPattern.ReplaceAllStringFunc(text, func(id string) string {
		n, ok := numbers[id]
		if !ok {
			n = len(numbers) + 1
			numbers[id] = n
		}

		return fmt.Sprintf("provider-id-%d", n)
	})
}

// normalizeResources returns the text of each resource without the members that
// Normalize leaves out, sorted by URN. Two resources can have one URN, for
// example after a replacement whose delete failed. They keep their order.
func normalizeResources(resources []any) ([]string, error) {
	slices.SortStableFunc(resources, func(a, b any) int {
		return strings.Compare(resourceURN(a), resourceURN(b))
	})

	out := make([]string, 0, len(resources))

	for i, res := range resources {
		dropRunMembers(res)

		text, err := json.Marshal(res, json.Deterministic(true))
		if err != nil {
			return nil, fmt.Errorf("encode resource %d: %w", i, err)
		}

		out = append(out, resourceURN(res)+" "+string(text))
	}

	return out, nil
}

// dropRunMembers removes from the resource res what Normalize leaves out.
func dropRunMembers(res any) {
	if r, ok := res.(map[string]any); ok {
		delete(r, "created")
		delete(r, "modified")
		dropEmptyDependencies(r)
	}
}

// dropEmptyDependencies removes each property of r that depends on no resource.
func dropEmptyDependencies(r map[string]any) {
	const member = "propertyDependencies"

	properties, ok := r[member].(map[string]any)
	if !ok {
		return
	}

	maps.DeleteFunc(properties, func(_ string, urns any) bool {
		list, ok := urns.([]any)

		return ok && len(list) == 0
	})

	if len(properties) == 0 {
		delete(r, member)
	}
}

// Equal fails the test when the normalized forms of got and want differ.
// what names the result in the failure report.
func Equal(t *testing.T, what string, got, want []byte) {
	t.Helper()

	gotForm, err := Normalize(got)
	if err != nil {
		t.Fatalf("normalize %s: %v", what, err)
	}

	wantForm, err := Normalize(want)
	if err != nil {
		t.Fatalf("normalize the recorded export: %v", err)
	}

	if gotForm != wantForm {
		t.Fatalf("%s differs from the recorded export:\ngot\n%s\nwant\n%s", what, clip(gotForm), clip(wantForm))
	}
}

// resourceURN returns the URN of a decoded resource, or "" when the value has
// none.
func resourceURN(v any) string {
	obj, ok := v.(map[string]any)
	if !ok {
		return ""
	}

	urn, ok := obj["urn"].(string)
	if !ok {
		return ""
	}

	return urn
}

// clip shortens a canonical export for the failure report.
func clip(s string) string {
	const limit = 8000
	if len(s) <= limit {
		return s
	}

	return s[:limit] + "..."
}

// opener returns a base opener that serves base, and counts the readers it
// opens and the readers that are closed.
type opener struct {
	base   []byte
	mu     sync.Mutex
	opened int
	closed int
}

func (o *opener) open(context.Context) (io.ReadCloser, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.opened++

	return &countedReader{Reader: bytes.NewReader(o.base), opener: o, done: false}, nil
}

// readerCounts holds the number of base readers that a replay opened and
// closed.
type readerCounts struct {
	opened int
	closed int
}

// counts returns the number of opened and closed readers.
func (o *opener) counts() readerCounts {
	o.mu.Lock()
	defer o.mu.Unlock()

	return readerCounts{opened: o.opened, closed: o.closed}
}

// countedReader is a base reader that tells its opener when it is closed.
type countedReader struct {
	*bytes.Reader

	opener *opener
	done   bool
}

func (r *countedReader) Close() error {
	r.opener.mu.Lock()
	defer r.opener.mu.Unlock()

	if !r.done {
		r.done = true
		r.opener.closed++
	}

	return nil
}

// replay runs the replayer on c.Base and batches, and returns the output.
func replay(ctx context.Context, r stack.JournalReplayer, o *opener, batches [][]byte) ([]byte, error) {
	var out bytes.Buffer

	err := r.Replay(ctx, o.open, batches, &out)

	return out.Bytes(), err
}

// testCorpusCase replays the stored batches of c on its base and compares
// the result with the recorded export.
func testCorpusCase(t *testing.T, r stack.JournalReplayer, c Case) {
	t.Helper()

	o := &opener{base: c.Base, mu: sync.Mutex{}, opened: 0, closed: 0}

	got, err := replay(t.Context(), r, o, c.Batches)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}

	Equal(t, "the replay of the stored batches", got, c.Export)
}

// testClosesBase checks that the replay opens the base at least one time and
// closes each reader that it opens.
func testClosesBase(t *testing.T, r stack.JournalReplayer, c Case) {
	t.Helper()

	o := &opener{base: c.Base, mu: sync.Mutex{}, opened: 0, closed: 0}

	if _, err := replay(t.Context(), r, o, c.Batches); err != nil {
		t.Fatalf("replay: %v", err)
	}

	if n := o.counts(); n.opened == 0 || n.closed != n.opened {
		t.Fatalf("base readers: %d opened, %d closed; want at least 1, all closed", n.opened, n.closed)
	}
}

// testNoBatches checks that a replay of no batches writes the base in a
// checkpoint.
func testNoBatches(t *testing.T, r stack.JournalReplayer, c Case) {
	t.Helper()

	o := &opener{base: c.Base, mu: sync.Mutex{}, opened: 0, closed: 0}

	got, err := replay(t.Context(), r, o, nil)
	if err != nil {
		t.Fatalf("replay of no batches: %v", err)
	}

	gotForm, err := Normalize(got)
	if err != nil {
		t.Fatalf("normalize the replay of no batches: %v", err)
	}

	// The base is a bare deployment, and the replay writes a checkpoint that
	// holds it. No resource of the base has a feature that needs version 4.
	checkpoint := slices.Concat([]byte(`{"version":3,"deployment":`), c.Base, []byte(`}`))

	baseForm, err := Normalize(checkpoint)
	if err != nil {
		t.Fatalf("normalize the base: %v", err)
	}

	if gotForm != baseForm {
		t.Fatalf("replay of no batches:\ngot\n%s\nwant the base\n%s", clip(gotForm), clip(baseForm))
	}
}

// testOpenError checks that an error of the base opener is returned, so the
// service does not store a checkpoint built from no base.
func testOpenError(t *testing.T, r stack.JournalReplayer, c Case) {
	t.Helper()

	failing := func(context.Context) (io.ReadCloser, error) { return nil, errBaseOpen }

	var out bytes.Buffer

	err := r.Replay(t.Context(), failing, c.Batches, &out)
	if !errors.Is(err, errBaseOpen) {
		t.Fatalf("err = %v, want the error of the base opener", err)
	}
}

// testEndedContext checks that a replay under an ended context stops with an
// error that holds the context error.
func testEndedContext(t *testing.T, r stack.JournalReplayer, c Case) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	o := &opener{base: c.Base, mu: sync.Mutex{}, opened: 0, closed: 0}

	if _, err := replay(ctx, r, o, c.Batches); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}

	if n := o.counts(); n.closed != n.opened {
		t.Fatalf("base readers: %d opened, %d closed; want all closed", n.opened, n.closed)
	}
}

// testBadBatch checks that a batch that is not a journal batch is refused
// with an error, and that the base readers are closed.
func testBadBatch(t *testing.T, r stack.JournalReplayer, c Case) {
	t.Helper()

	o := &opener{base: c.Base, mu: sync.Mutex{}, opened: 0, closed: 0}
	batches := append(slices.Clone(c.Batches), []byte(`{"entries":[{"sequenceID":"x"}]}`))

	if _, err := replay(t.Context(), r, o, batches); err == nil {
		t.Fatal("err = nil, want a refusal of the batch")
	}

	if n := o.counts(); n.closed != n.opened {
		t.Fatalf("base readers: %d opened, %d closed; want all closed", n.opened, n.closed)
	}
}

// testOverBound checks that the replay of c, which passes a bound of the
// replayer, returns an error that holds a stack.ReplayBound with the name of
// the bound and a count over a limit that is not zero, so that the server
// answers 413 and names the bound. It also checks that the replay closes each
// base reader that it opens.
func testOverBound(t *testing.T, r stack.JournalReplayer, c Case) {
	t.Helper()

	o := &opener{base: c.Base, mu: sync.Mutex{}, opened: 0, closed: 0}

	_, err := replay(t.Context(), r, o, c.Batches)

	bound, ok := errors.AsType[stack.ReplayBound](err)
	if !ok || bound == nil {
		t.Fatalf("err = %v, want an error that holds a stack.ReplayBound", err)
	}

	limit := bound.ReplayBound()
	if limit.Bound == "" || limit.Limit <= 0 || limit.Count <= limit.Limit {
		t.Fatalf("bound = %+v, want the name of the bound and a count over a limit that is not zero", limit)
	}

	if _, named := stack.ReplayBoundMessage(err); !named {
		t.Fatalf("ReplayBoundMessage(%v) reports no bound, want the message of the answer", err)
	}

	if n := o.counts(); n.closed != n.opened {
		t.Fatalf("base readers: %d opened, %d closed; want all closed", n.opened, n.closed)
	}
}
