// Package sourcetest is the conformance suite of source.Store. Each adapter
// runs it, so that every database gives the same answers.
package sourcetest

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	portsource "opendustpan.org/opendustpan/pkg/source"
)

// Harness is one empty store and the rows around it that a case needs.
type Harness struct {
	Store source.Store
	Sweep source.SweepStore
	// Namespace makes the namespace name when it does not exist, and returns
	// its current fence.
	Namespace func(t *testing.T, name namespace.Name) namespace.Fence
	// NamespaceID returns the stable ID of the namespace name.
	NamespaceID func(t *testing.T, name namespace.Name) namespace.ID
	// SetJob writes a job with the ID and the state in the namespace. The job
	// got the state at the time at. A second call replaces the state.
	SetJob func(t *testing.T, ns namespace.Name, id, state string, at time.Time)
	// SetFetch writes the durable operation of the fetch of the snapshot id, with
	// the start key source.FetchKey, in one of the states of a durable operation.
	SetFetch func(t *testing.T, id, state string)
}

// Factory returns a new harness for one case.
type Factory func(t *testing.T) Harness

type suiteCase struct {
	test func(t *testing.T, h Harness)
	name string
}

// Run runs every case of the suite.
func Run(t *testing.T, newHarness Factory) {
	t.Helper()

	for _, tc := range allCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.test(t, newHarness(t))
		})
	}
}

func allCases() []suiteCase {
	return []suiteCase{
		{testBegin, "begin makes a snapshot that is not ready and get returns each field"},
		{testBeginAgain, "begin with the same request returns the live snapshot"},
		{testBeginConcurrent, "begin at the same time makes one snapshot"},
		{testBeginOther, "begin with another commit, filter or namespace makes another snapshot"},
		{testBeginInvalid, "begin refuses an invalid request and an invalid job ID"},
		{testUnknownNamespace, "a write in an unknown namespace is not found"},
		{testFence, "each write refuses a stale fence and changes nothing"},
		{testForeignNamespace, "a snapshot of another namespace is not found"},
		{testComplete, "complete makes the snapshot ready one time"},
		{testCompleteInvalid, "complete refuses an invalid pack"},
		{testFail, "fail keeps the first reason and the next begin starts again"},
		{testFailInvalid, "fail refuses an invalid reason"},
		{testStates, "expired and delete know each state of a job"},
		{testExpired, "expired lists a snapshot after the end of its last job"},
		{testExpiredLink, "expired and delete keep a snapshot of a job that starts"},
		{testExpiredPage, "expired lists the oldest IDs of every namespace up to the limit"},
		{testDelete, "retire ends a snapshot and delete removes it"},
		{testLostFetch, "a fetch with no result does not block its commit"},
		{testExpiredPages, "expired gives pages"},
		{testOfJob, "a job has the snapshot that it linked to last"},
	}
}

// never returns a time after every time of a case.
func never() time.Time {
	return time.Date(2100, time.January, 1, 0, 0, 0, 0, time.UTC)
}

const (
	nsAcme   namespace.Name = "acme"
	nsGlobex namespace.Name = "globex"

	commitA = "0123456789abcdef0123456789abcdef01234567"
	commitB = "89abcdef0123456789abcdef0123456789abcdef"

	missingID = "src-missing"

	// page is a limit above the number of snapshots of each case.
	page = 10
	// packBytes is the size of the pack of Pack.
	packBytes = 42
)

// Request returns a valid request in the namespace ns.
func Request(ns namespace.Name) source.Request {
	return source.Request{
		Namespace: ns, Connection: gitConnection, Repository: gitRepository, Commit: commitA, Format: source.FormatSHA1,
		Filter: portsource.Filter{
			Submodules: nil, LargeFiles: nil, FailOnDenied: false, ProtectedBranches: []string{gitBranch},
		},
	}
}

// Pack returns a valid pack with a new blob name.
func Pack() source.Pack {
	return source.Pack{Blob: source.NewPackBlob(), SHA256: strings.Repeat("ab", sha256.Size), Size: packBytes}
}

func begin(t *testing.T, h Harness, r source.Request, jobID string) source.Snapshot {
	t.Helper()

	s, _, err := h.Store.Begin(t.Context(), r, jobID, h.Namespace(t, r.Namespace))
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}

	return s
}

func getAcme(t *testing.T, h Harness, id string) source.Snapshot {
	t.Helper()

	s, err := h.Store.Get(t.Context(), nsAcme, id)
	if err != nil {
		t.Fatalf("Get(%s): %v", id, err)
	}

	return s
}

func wantErr(t *testing.T, what string, err, want error) {
	t.Helper()

	if !errors.Is(err, want) {
		t.Errorf("%s = %v, want %v", what, err, want)
	}
}

func testBegin(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, nsAcme)
	r := Request(nsAcme)

	s, created, err := h.Store.Begin(t.Context(), r, "job-1", fence)
	if err != nil || !created {
		t.Fatalf("Begin = created %v, %v, want a new snapshot", created, err)
	}

	if !strings.HasPrefix(s.ID, source.SnapshotIDPrefix) || s.NamespaceID != h.NamespaceID(t, nsAcme) {
		t.Errorf("Begin = ID %q in namespace %q, want a snapshot ID and the ID of the namespace", s.ID, s.NamespaceID)
	}

	checkFetching(t, &s)

	got := getAcme(t, h, s.ID)
	if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", s) {
		t.Errorf("Get = %+v, want %+v", got, s)
	}

	if source.SnapshotKey(&got.Request) != source.SnapshotKey(&r) || got.Request.Namespace != nsAcme {
		t.Errorf("Get gave the request %+v, want %+v", got.Request, r)
	}
}

// checkFetching checks that s is a snapshot whose fetch did not end.
func checkFetching(t *testing.T, s *source.Snapshot) {
	t.Helper()

	if s.Ready || s.Failed != "" || s.Pack != (source.Pack{Blob: "", SHA256: "", Size: 0}) || !s.EndedAt.IsZero() {
		t.Errorf("the snapshot is %+v, want a fetch that did not end", s)
	}

	if s.CreatedAt.IsZero() {
		t.Error("the snapshot has no creation time")
	}
}

func testBeginAgain(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, nsAcme)
	first := begin(t, h, Request(nsAcme), "job-1")

	for _, id := range []string{"job-1", "job-2"} {
		s, created, err := h.Store.Begin(t.Context(), Request(nsAcme), id, fence)
		if err != nil || created || s.ID != first.ID {
			t.Errorf("Begin for %s = %s, created %v, %v, want %s again", id, s.ID, created, err, first.ID)
		}
	}

	if err := h.Store.Complete(t.Context(), first.ID, Pack(), fence); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	s, created, err := h.Store.Begin(t.Context(), Request(nsAcme), "job-3", fence)
	if err != nil || created || s.ID != first.ID || !s.Ready {
		t.Errorf("Begin = %+v, created %v, %v, want the ready snapshot", s, created, err)
	}
}

func testBeginConcurrent(t *testing.T, h Harness) {
	t.Helper()

	const callers = 8

	fence := h.Namespace(t, nsAcme)

	var (
		wg      sync.WaitGroup
		ids     [callers]string
		created [callers]bool
		errs    [callers]error
	)

	for i := range callers {
		wg.Go(func() {
			s, made, err := h.Store.Begin(t.Context(), Request(nsAcme), fmt.Sprintf("job-%d", i), fence)
			ids[i], created[i], errs[i] = s.ID, made, err
		})
	}

	wg.Wait()

	makers := 0

	for i := range callers {
		if errs[i] != nil || ids[i] != ids[0] {
			t.Errorf("caller %d got %q, %v, want %q", i, ids[i], errs[i], ids[0])
		}

		if created[i] {
			makers++
		}
	}

	if makers != 1 {
		t.Errorf("%d callers made the snapshot, want 1", makers)
	}
}

func testBeginOther(t *testing.T, h Harness) {
	t.Helper()

	h.Namespace(t, nsGlobex)

	commit, filter := Request(nsAcme), Request(nsAcme)
	commit.Commit = commitB
	filter.Filter.FailOnDenied = true

	seen := map[string]bool{begin(t, h, Request(nsAcme), "job-1").ID: true}

	other := Request(nsGlobex)

	for name, r := range map[string]*source.Request{"commit": &commit, "filter": &filter, "namespace": &other} {
		id := begin(t, h, *r, "job-1").ID
		if seen[id] {
			t.Errorf("another %s gave the same snapshot %s", name, id)
		}

		seen[id] = true
	}
}

func testBeginInvalid(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, nsAcme)

	branch := Request(nsAcme)
	branch.Commit = "main"

	_, _, err := h.Store.Begin(t.Context(), branch, "job-1", fence)
	wantErr(t, "Begin with a branch", err, portsource.ErrInvalid)

	for _, repository := range []string{"", "a\x00b", "\xff", strings.Repeat("a", page<<page)} {
		r := Request(nsAcme)
		r.Repository = repository

		_, _, err = h.Store.Begin(t.Context(), r, "job-1", fence)
		wantErr(t, fmt.Sprintf("Begin for the repository %.10q", repository), err, portsource.ErrInvalid)
	}

	for _, id := range []string{"", "1", "job-", "job-../x", "job-A", "job-1\n"} {
		_, _, err = h.Store.Begin(t.Context(), Request(nsAcme), id, fence)
		wantErr(t, fmt.Sprintf("Begin for the job %q", id), err, portsource.ErrInvalid)
	}
}

func testUnknownNamespace(t *testing.T, h Harness) {
	t.Helper()

	fence := namespace.Fence{Namespace: "nowhere", FailoverVersion: 1}

	_, _, err := h.Store.Begin(t.Context(), Request("nowhere"), "job-1", fence)
	wantErr(t, "Begin", err, namespace.ErrNotFound)

	for _, name := range []namespace.Name{"nowhere", "", "a\x00", "\xff"} {
		_, err = h.Store.Get(t.Context(), name, missingID)
		wantErr(t, fmt.Sprintf("Get in %q", name), err, source.ErrNotFound)
	}
}

func testFence(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, nsAcme)
	globex := h.Namespace(t, nsGlobex)
	s := begin(t, h, Request(nsAcme), "job-1")

	stale := fence
	stale.FailoverVersion++

	_, _, err := h.Store.Begin(t.Context(), Request(nsAcme), "job-1", stale)
	wantErr(t, "Begin with a stale fence", err, namespace.ErrFenced)

	_, _, err = h.Store.Begin(t.Context(), Request(nsAcme), "job-1", globex)
	wantErr(t, "Begin with the fence of another namespace", err, namespace.ErrFenced)

	wantErr(t, "Complete", h.Store.Complete(t.Context(), s.ID, Pack(), stale), namespace.ErrFenced)
	wantErr(t, "Fail", h.Store.Fail(t.Context(), s.ID, "no access", stale), namespace.ErrFenced)
	wantErr(t, "Delete", h.Sweep.Delete(t.Context(), s.ID, stale), namespace.ErrFenced)
	wantErr(t, "Retire", h.Sweep.Retire(t.Context(), s.ID, never(), stale), namespace.ErrFenced)

	if got := getAcme(t, h, s.ID); got.Ready || got.Failed != "" {
		t.Errorf("a refused write changed the snapshot: %+v", got)
	}
}

func testForeignNamespace(t *testing.T, h Harness) {
	t.Helper()

	h.Namespace(t, nsAcme)

	globex := h.Namespace(t, nsGlobex)
	id := begin(t, h, Request(nsAcme), "job-1").ID

	for _, each := range []string{id, missingID, "", "'", "src-1\x00", "src-\xff"} {
		_, err := h.Store.Get(t.Context(), nsGlobex, each)
		wantErr(t, "Get", err, source.ErrNotFound)
		wantErr(t, "Complete", h.Store.Complete(t.Context(), each, Pack(), globex), source.ErrNotFound)
		wantErr(t, "Fail", h.Store.Fail(t.Context(), each, "no access", globex), source.ErrNotFound)
		wantErr(t, "Delete", h.Sweep.Delete(t.Context(), each, globex), source.ErrNotFound)
		wantErr(t, "Retire", h.Sweep.Retire(t.Context(), each, never(), globex), source.ErrNotFound)
	}

	if got := getAcme(t, h, id); got.Ready || got.Failed != "" {
		t.Errorf("a write of another namespace changed the snapshot: %+v", got)
	}
}

func testComplete(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, nsAcme)
	id := begin(t, h, Request(nsAcme), "job-1").ID
	pack := Pack()

	for range 2 {
		if err := h.Store.Complete(t.Context(), id, pack, fence); err != nil {
			t.Fatalf("Complete: %v", err)
		}
	}

	wantErr(t, "Complete with another pack", h.Store.Complete(t.Context(), id, Pack(), fence), source.ErrConflict)
	wantErr(t, "Fail of a ready snapshot", h.Store.Fail(t.Context(), id, "late", fence), source.ErrConflict)

	got := getAcme(t, h, id)
	if !got.Ready || got.Failed != "" || got.Pack != pack || got.EndedAt.Before(got.CreatedAt) {
		t.Errorf("Get = %+v, want a ready snapshot with the first pack", got)
	}
}

func testCompleteInvalid(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, nsAcme)
	id := begin(t, h, Request(nsAcme), "job-1").ID

	for name, change := range map[string]func(p *source.Pack){
		"no blob":              func(p *source.Pack) { p.Blob = "" },
		"a path in the blob":   func(p *source.Pack) { p.Blob = "pack-1/../../x" },
		"a short hash":         func(p *source.Pack) { p.SHA256 = p.SHA256[1:] },
		"an uppercase hash":    func(p *source.Pack) { p.SHA256 = strings.ToUpper(p.SHA256) },
		"no size":              func(p *source.Pack) { p.Size = 0 },
		"a size above the cap": func(p *source.Pack) { p.Size = source.MaxPack + 1 },
	} {
		p := Pack()
		change(&p)
		wantErr(t, name, h.Store.Complete(t.Context(), id, p, fence), portsource.ErrInvalid)
	}

	if got := getAcme(t, h, id); got.Ready {
		t.Error("an invalid pack made the snapshot ready")
	}
}

func testFail(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, nsAcme)
	id := begin(t, h, Request(nsAcme), "job-1").ID

	for _, reason := range []string{"the Git host refused the token", "another reason"} {
		if err := h.Store.Fail(t.Context(), id, reason, fence); err != nil {
			t.Fatalf("Fail: %v", err)
		}
	}

	wantErr(t, "Complete of a failed snapshot", h.Store.Complete(t.Context(), id, Pack(), fence), source.ErrConflict)

	got := getAcme(t, h, id)
	if got.Ready || got.Failed != "the Git host refused the token" || got.EndedAt.IsZero() {
		t.Errorf("Get = %+v, want the first reason", got)
	}

	s, created, err := h.Store.Begin(t.Context(), Request(nsAcme), "job-2", fence)
	if err != nil || !created || s.ID == id {
		t.Errorf("Begin after a failure = %s, created %v, %v, want a new snapshot", s.ID, created, err)
	}
}

func testFailInvalid(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, nsAcme)
	id := begin(t, h, Request(nsAcme), "job-1").ID

	for _, reason := range []string{"", "a\nb", "a\x00b", "\xff", strings.Repeat("a", source.MaxReason+1)} {
		wantErr(t, fmt.Sprintf("Fail(%.10q)", reason), h.Store.Fail(t.Context(), id, reason, fence),
			portsource.ErrInvalid)
	}

	if err := h.Store.Fail(t.Context(), id, strings.Repeat("a", source.MaxReason), fence); err != nil {
		t.Errorf("Fail with the longest reason: %v", err)
	}
}

func expired(t *testing.T, h Harness, at time.Time, limit int) []string {
	t.Helper()

	list, err := h.Sweep.Expired(t.Context(), at, "", limit)
	if err != nil {
		t.Fatalf("Expired: %v", err)
	}

	ids := make([]string, 0, len(list))
	for i := range list {
		ids = append(ids, list[i].ID)
	}

	return ids
}

// testStates checks each state of a job, so that a new state cannot keep the
// code of a customer forever or delete the code of an open job.
func testStates(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, nsAcme)

	for _, state := range job.States() {
		s := begin(t, h, Request(nsAcme), "job-1")
		later := s.CreatedAt.Add(time.Hour)

		h.SetJob(t, nsAcme, "job-1", string(state), s.CreatedAt)

		if ids := expired(t, h, later, page); (len(ids) == 1) != state.Terminal() {
			t.Errorf("Expired = %v for a job in the state %s, want the snapshot: %v", ids, state, state.Terminal())
		}

		err := h.Sweep.Retire(t.Context(), s.ID, later, fence)
		if state.Terminal() && err == nil {
			err = h.Sweep.Delete(t.Context(), s.ID, fence)
		}

		if state.Terminal() && err != nil {
			t.Errorf("Delete for a job in the state %s: %v", state, err)
		}

		if !state.Terminal() {
			wantErr(t, "Retire for a job in the state "+string(state), err, source.ErrConflict)
		}
	}
}

func testExpired(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, nsAcme)
	s := begin(t, h, Request(nsAcme), "job-1")
	hour := s.CreatedAt.Add(time.Hour)
	end := hour.Add(time.Minute)

	begin(t, h, Request(nsAcme), "job-2")
	h.SetJob(t, nsAcme, "job-1", string(job.StateSucceeded), hour)

	unused := func(what string, before time.Time) {
		t.Helper()

		if ids := expired(t, h, before, page); len(ids) != 0 {
			t.Errorf("Expired = %v %s, want none", ids, what)
		}

		wantErr(t, "Retire "+what, h.Sweep.Retire(t.Context(), s.ID, before, fence), source.ErrConflict)
	}

	h.SetJob(t, nsAcme, "job-2", string(job.StateRunning), s.CreatedAt)
	unused("while a job is open", end.Add(time.Hour))

	h.SetJob(t, nsAcme, "job-2", string(job.StateCanceled), end)
	unused("at the end of the last job", end)

	list, err := h.Sweep.Expired(t.Context(), end.Add(time.Millisecond), "", page)
	want := source.Expired{ID: s.ID, NamespaceID: s.NamespaceID, Namespace: nsAcme}

	if err != nil || len(list) != 1 || list[0] != want {
		t.Errorf("Expired after the end of the last job = %+v, %v, want %+v", list, err, want)
	}
}

// laterTime returns a time of the store that is after every write before the
// call. It starts snapshots of globex until the clock of the store moves.
func laterTime(t *testing.T, h Harness) time.Time {
	t.Helper()

	var first time.Time

	for i := 0; ; i++ {
		r := Request(nsGlobex)
		r.Repository = fmt.Sprintf("globex/clock-%d", i)

		now := begin(t, h, r, "job-1").CreatedAt
		if first.IsZero() {
			first = now
		}

		if now.After(first) {
			return now
		}
	}
}

// testExpiredLink proves that the time of a link counts alone. A job starts
// between the read of Expired and Delete, and the row of the job does not exist
// yet.
func testExpiredLink(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, nsAcme)
	h.Namespace(t, nsGlobex)

	s := begin(t, h, Request(nsAcme), "job-1")
	before := laterTime(t, h)

	if again := begin(t, h, Request(nsAcme), "job-1"); again.ID != s.ID {
		t.Fatalf("Begin = %s, want %s again", again.ID, s.ID)
	}

	if ids := expired(t, h, before, source.MaxExpired); slices.Contains(ids, s.ID) {
		t.Errorf("Expired = %v just after a job linked to it, want no %s", ids, s.ID)
	}

	wantErr(t, "Retire just after a job linked to it", h.Sweep.Retire(t.Context(), s.ID, before, fence),
		source.ErrConflict)
}

func testExpiredPage(t *testing.T, h Harness) {
	t.Helper()

	h.Namespace(t, nsAcme)
	h.Namespace(t, nsGlobex)

	// No row exists for these jobs, so only the times of the links count.
	a, b := begin(t, h, Request(nsAcme), "job-1"), begin(t, h, Request(nsGlobex), "job-2")
	want := []string{a.ID, b.ID}
	slices.Sort(want)

	if ids := expired(t, h, a.CreatedAt, page); len(ids) != 0 {
		t.Errorf("Expired = %v at the creation, want none", ids)
	}

	if ids := expired(t, h, never(), page); !slices.Equal(ids, want) {
		t.Errorf("Expired = %v, want %v", ids, want)
	}

	if ids := expired(t, h, never(), 1); !slices.Equal(ids, want[:1]) {
		t.Errorf("Expired with the limit 1 = %v, want %v", ids, want[:1])
	}

	for _, limit := range []int{-1, 0, source.MaxExpired + 1} {
		_, err := h.Sweep.Expired(t.Context(), never(), "", limit)
		wantErr(t, fmt.Sprintf("Expired with the limit %d", limit), err, portsource.ErrInvalid)
	}
}

func testDelete(t *testing.T, h Harness) {
	t.Helper()
	checkHostileExists(t, h)

	fence := h.Namespace(t, nsAcme)

	for name, set := range map[string]func(id string) error{
		"fetching": func(string) error { return nil },
		"ready":    func(id string) error { return h.Store.Complete(t.Context(), id, Pack(), fence) },
		"failed":   func(id string) error { return h.Store.Fail(t.Context(), id, "no access", fence) },
	} {
		s := begin(t, h, Request(nsAcme), "job-1")
		if err := set(s.ID); err != nil {
			t.Fatalf("set the state %s: %v", name, err)
		}

		h.SetJob(t, nsAcme, "job-1", string(job.StateExpired), s.CreatedAt)
		wantErr(t, "Delete before Retire of a snapshot that is "+name, h.Sweep.Delete(t.Context(), s.ID, fence),
			source.ErrConflict)

		// A second sweep finds a retired snapshot at any time.
		for _, before := range []time.Time{never(), time.UnixMilli(0)} {
			if err := h.Sweep.Retire(t.Context(), s.ID, before, fence); err != nil {
				t.Fatalf("Retire of a snapshot that is %s: %v", name, err)
			}
		}

		checkRetired(t, h, s.ID, fence)

		if err := h.Sweep.Delete(t.Context(), s.ID, fence); err != nil {
			t.Fatalf("Delete: %v", err)
		}

		if exists(t, h, s.ID) {
			t.Error("Exists after Delete = true, want false")
		}

		wantErr(t, "a second Delete", h.Sweep.Delete(t.Context(), s.ID, fence), source.ErrNotFound)
		wantErr(t, "Retire after Delete", h.Sweep.Retire(t.Context(), s.ID, never(), fence), source.ErrNotFound)

		if ids := expired(t, h, s.CreatedAt, page); len(ids) != 0 {
			t.Errorf("Expired after Delete = %v, want none", ids)
		}
	}
}

// checkHostileExists checks that Exists gives an error for a text that is not an ID,
// so that a sweep does not take it for a snapshot that is gone.
func checkHostileExists(t *testing.T, h Harness) {
	t.Helper()

	for _, id := range []string{"", "job-1", "src-1/x", "SRC-1"} {
		_, err := h.Sweep.Exists(t.Context(), id)
		wantErr(t, "Exists of a text that is not an ID", err, portsource.ErrInvalid)
	}
}

// exists returns the answer of Exists.
func exists(t *testing.T, h Harness, id string) bool {
	t.Helper()

	got, err := h.Sweep.Exists(t.Context(), id)
	if err != nil {
		t.Errorf("Exists(%q): %v", id, err)
	}

	return got
}

// checkRetired checks that nothing uses a snapshot whose blobs a sweep deletes,
// and that the next sweep still finds it after a crash.
func checkRetired(t *testing.T, h Harness, id string, fence namespace.Fence) {
	t.Helper()

	_, err := h.Store.Get(t.Context(), nsAcme, id)
	wantErr(t, "Get after Retire", err, source.ErrNotFound)

	_, err = h.Store.OfJob(t.Context(), nsAcme, "job-1")
	wantErr(t, "OfJob after Retire", err, source.ErrNotFound)
	if !exists(t, h, id) {
		t.Error("Exists after Retire = false, want true")
	}

	wantErr(t, "Complete after Retire", h.Store.Complete(t.Context(), id, Pack(), fence), source.ErrConflict)
	wantErr(t, "Fail after Retire", h.Store.Fail(t.Context(), id, "no access", fence), source.ErrConflict)

	if ids := expired(t, h, time.UnixMilli(0), page); !slices.Equal(ids, []string{id}) {
		t.Errorf("Expired after Retire = %v, want %s at any time", ids, id)
	}

	r := Request(nsAcme)

	again, created, err := h.Store.Begin(t.Context(), r, "job-2", fence)
	if err != nil || !created || again.ID == id {
		t.Errorf("Begin after Retire = %s, %v, %v, want a new snapshot", again.ID, created, err)
	}

	h.SetJob(t, nsAcme, "job-2", string(job.StateExpired), again.CreatedAt)

	if err = h.Sweep.Retire(t.Context(), again.ID, never(), fence); err != nil {
		t.Errorf("Retire of the new snapshot: %v", err)
	}

	if err = h.Sweep.Delete(t.Context(), again.ID, fence); err != nil {
		t.Errorf("Delete of the new snapshot: %v", err)
	}
}

// testLostFetch proves that a fetch that ended with no result does not block
// its commit. The runner of the durable operations can end an operation with no
// call of its handler.
func testLostFetch(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, nsAcme)
	last := begin(t, h, Request(nsAcme), "job-0")

	for _, state := range []durable.State{durable.StateFailed, durable.StateCanceled, durable.StateSucceeded} {
		for _, open := range []durable.State{durable.StatePending, durable.StateRunning} {
			h.SetFetch(t, last.ID, string(open))

			if again := begin(t, h, Request(nsAcme), "job-1"); again.ID != last.ID || again.Failed != "" {
				t.Errorf("Begin with a fetch that is %s = %s, %q, want %s", open, again.ID, again.Failed, last.ID)
			}
		}

		last = loseFetch(t, h, last.ID, state, "job-1")
	}

	// A worker that is late does not replace the reason that Get gave.
	h.SetFetch(t, last.ID, string(durable.StateFailed))

	reason := getAcme(t, h, last.ID).Failed
	if err := h.Store.Fail(t.Context(), last.ID, "a late worker", fence); err != nil {
		t.Errorf("Fail after a lost fetch: %v", err)
	}

	if got := getAcme(t, h, last.ID).Failed; got != reason {
		t.Errorf("the reason after a late Fail = %q, want %q", got, reason)
	}

	last = begin(t, h, Request(nsAcme), "job-1")

	// The operation of a fetch with a result ends too, and changes nothing.
	if err := h.Store.Complete(t.Context(), last.ID, Pack(), fence); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	h.SetFetch(t, last.ID, string(durable.StateSucceeded))

	if again := begin(t, h, Request(nsAcme), "job-1"); again.ID != last.ID || !again.Ready {
		t.Errorf("Begin = %s, ready %v, want the ready snapshot %s", again.ID, again.Ready, last.ID)
	}
}

// loseFetch ends the operation of the snapshot id with no result, and returns
// the snapshot that the next job start makes.
func loseFetch(t *testing.T, h Harness, id string, state durable.State, jobID string) source.Snapshot {
	t.Helper()

	h.SetFetch(t, id, string(state))

	if got := getAcme(t, h, id); got.Failed == "" || got.Ready {
		t.Errorf("Get with a fetch that is %s: failed %q, ready %v, want a reason", state, got.Failed, got.Ready)
	}

	reason := getAcme(t, h, id).Failed

	// The launcher finds the snapshot by its job.
	if got, err := h.Store.OfJob(t.Context(), nsAcme, jobID); err != nil || got.Failed != reason {
		t.Errorf("OfJob with a fetch that is %s = %q, %v, want %q", state, got.Failed, err, reason)
	}

	wantErr(t, "Complete after a fetch that is "+string(state),
		h.Store.Complete(t.Context(), id, Pack(), h.Namespace(t, nsAcme)), source.ErrConflict)

	next, created, err := h.Store.Begin(t.Context(), Request(nsAcme), jobID, h.Namespace(t, nsAcme))
	if err != nil || !created || next.ID == id {
		t.Fatalf("Begin with a fetch that is %s = %s, %v, %v, want a new snapshot", state, next.ID, created, err)
	}

	if got := getAcme(t, h, id).Failed; got != reason {
		t.Errorf("the reason after a new Begin = %q, want %q", got, reason)
	}

	return next
}

// testExpiredPages proves that a page starts after an ID, so that snapshots
// that a sweep cannot delete do not hide the others.
func testExpiredPages(t *testing.T, h Harness) {
	t.Helper()

	const (
		snapshots = 5
		perPage   = 2
	)

	h.Namespace(t, nsAcme)

	for i := range snapshots {
		r := Request(nsAcme)
		r.Repository = fmt.Sprintf("acme/repo-%d", i)
		begin(t, h, r, "job-1")
	}

	h.SetJob(t, nsAcme, "job-1", string(job.StateFailed), time.UnixMilli(1))

	got := make([]string, 0, snapshots)
	after := ""

	for range snapshots {
		list, err := h.Sweep.Expired(t.Context(), never(), after, perPage)
		if err != nil {
			t.Fatalf("Expired after %q: %v", after, err)
		}

		for i := range list {
			after = list[i].ID
			got = append(got, after)
		}
	}

	if all := expired(t, h, never(), page); len(all) != snapshots || !slices.Equal(got, all) {
		t.Errorf("pages = %v, want %v", got, all)
	}

	_, err := h.Sweep.Expired(t.Context(), never(), "job-1", perPage)
	wantErr(t, "Expired after a text that is not an ID", err, portsource.ErrInvalid)
}

func testOfJob(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, nsAcme)
	h.Namespace(t, nsGlobex)

	first := begin(t, h, Request(nsAcme), "job-1")
	begin(t, h, Request(nsGlobex), "job-2")

	other := Request(nsAcme)
	other.Repository = "acme/other"
	begin(t, h, other, "job-3")

	check := func(want string) {
		t.Helper()

		if got, err := h.Store.OfJob(t.Context(), nsAcme, "job-1"); err != nil || got.ID != want {
			t.Errorf("OfJob = %s, %v, want %s", got.ID, err, want)
		}
	}

	check(first.ID)

	for _, id := range []string{"job-2", "job-9", "", "job-1\x00", "\xff"} {
		_, err := h.Store.OfJob(t.Context(), nsAcme, id)
		wantErr(t, fmt.Sprintf("OfJob(%q)", id), err, source.ErrNotFound)
	}

	// The job starts again on the same commit after a failed fetch.
	if err := h.Store.Fail(t.Context(), first.ID, "no access", fence); err != nil {
		t.Fatalf("Fail: %v", err)
	}

	// The links are in one millisecond or two, and the IDs are random. The
	// order must not depend on them.
	for i := range 40 {
		r := Request(nsAcme)
		r.Repository = fmt.Sprintf("acme/repo-%d", i%len(nsAcme))
		check(begin(t, h, r, "job-1").ID)
	}
}
