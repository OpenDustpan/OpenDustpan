package job_test

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/claimdenial"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var (
	errGiveBackJobRead   = errors.New("the job store is down")
	errGiveBackFenceRead = errors.New("the namespace store is down")
	errGiveBackGateRead  = errors.New("the gate store is down")
	errGiveBackAppend    = errors.New("the audit store is down")
)

// giveBackOps is a durable.Store that claims the same operation of job-1 on
// each call and counts the give-backs. Any other method of the port panics on
// the nil embedded interface.
type giveBackOps struct {
	durable.Store

	mu    sync.Mutex
	gives int
	// held is true while a claim holds the operation.
	held bool
	// next names the job of the operation. Empty means job-1.
	next job.ID
}

// Claim implements durable.Store.
func (o *giveBackOps) Claim(context.Context, durable.ClaimRequest) (durable.Operation, error) {
	if !o.take() {
		return durable.Operation{}, durable.ErrNoWork
	}

	claim := durable.Claim{Operation: "op-1", Owner: "runner-1", Token: 1, ExpiresAt: time.Time{}}

	return durable.Operation{
		ID:               "op-1",
		Key:              job.PhaseKey(o.jobID(), 0),
		Kind:             "",
		Version:          0,
		Input:            nil,
		State:            durable.StateRunning,
		Steps:            nil,
		Attempt:          0,
		Failures:         0,
		Expiries:         0,
		LivingExpiries:   0,
		DeadlineReleases: 0,
		LastError:        "",
		Claim:            claim,
		CancelRequested:  false,
		NotBefore:        time.Time{},
		CreatedAt:        time.Time{},
		UpdatedAt:        time.Time{},
	}, nil
}

// GiveBack implements durable.Store.
func (o *giveBackOps) GiveBack(context.Context, durable.Claim) error {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.gives++
	o.held = false

	return nil
}

// take takes the operation, and reports false when a claim holds it.
func (o *giveBackOps) take() bool {
	o.mu.Lock()
	defer o.mu.Unlock()

	free := !o.held
	o.held = true

	return free
}

// given returns the number of give-backs.
func (o *giveBackOps) given() int {
	o.mu.Lock()
	defer o.mu.Unlock()

	return o.gives
}

// jobID returns the job of the next operation.
func (o *giveBackOps) jobID() job.ID {
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.next == "" {
		return "job-1"
	}

	return o.next
}

// failingJobs is a job.Store whose Get returns err, or j when err is nil.
type failingJobs struct {
	job.Store

	j   job.Job
	err error
}

// Get implements job.Store.
func (s *failingJobs) Get(context.Context, job.ID) (job.Job, error) {
	return s.j, s.err
}

// Apply implements job.Store. It stores nothing, so the claimer gives the claim
// back with no wait.
func (*failingJobs) Apply(context.Context, job.Change, namespace.Fence, []audit.Entry) (job.Job, error) {
	return job.Job{}, errGiveBackJobRead
}

// failingNamespaces is a job.NamespaceReader that returns err, or ns when err
// is nil.
type failingNamespaces struct {
	ns  namespace.Namespace
	err error
}

// GetNamespace implements job.NamespaceReader.
func (r failingNamespaces) GetNamespace(context.Context, namespace.Name) (namespace.Namespace, error) {
	return r.ns, r.err
}

// failingGates is a job.GateGuard that returns err.
type failingGates struct{ err error }

// Enforced implements job.GateGuard.
func (g failingGates) Enforced(context.Context, identity.Object) ([]job.EnforcedGate, error) {
	return nil, g.err
}

// MissingParts implements job.GateGuard.
func (failingGates) MissingParts() error { return nil }

// serverAudit is an audit.ServerStore that keeps the entries it gets. It
// fails the first failures appends.
type serverAudit struct {
	mu       sync.Mutex
	entries  []audit.Entry
	failures int
}

// AppendServer implements audit.ServerStore.
func (a *serverAudit) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.failures > 0 {
		a.failures--

		return audit.Entry{}, errGiveBackAppend
	}

	a.entries = append(a.entries, e)

	return e, nil
}

// kept returns the entries that the auditor holds.
func (a *serverAudit) kept() []audit.Entry {
	a.mu.Lock()
	defer a.mu.Unlock()

	return append([]audit.Entry(nil), a.entries...)
}

// counted returns the sum of the counts of the entries.
func (a *serverAudit) counted(t *testing.T) int {
	t.Helper()

	total := 0

	entries := a.kept()
	for i := range entries {
		total += entryCount(t, &entries[i])
	}

	return total
}

// entryCount returns the count of give-backs that e carries.
func entryCount(t *testing.T, e *audit.Entry) int {
	t.Helper()

	for _, c := range e.Changes {
		if c.Key != "count" {
			continue
		}

		n, err := strconv.Atoi(c.New)
		if err != nil {
			t.Fatalf("count %q: %v", c.New, err)
		}

		return n
	}

	t.Fatalf("entry has no count: %+v", e.Changes)

	return 0
}

// entryCode returns the code of e.
func entryCode(e *audit.Entry) string {
	for _, c := range e.Changes {
		if c.Key == "code" {
			return c.New
		}
	}

	return ""
}

// giveBackClock is a clock that a test moves.
type giveBackClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *giveBackClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.at
}

func (c *giveBackClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.at = c.at.Add(d)
}

// giveBackCase is one read error of a claim.
type giveBackCase struct {
	name  string
	code  string
	cause error
	// text is the text of the error that the claimer returns, when it hides
	// the cause.
	text  string
	build func(unit identity.Object, held namespace.Namespace) (job.Store, job.NamespaceReader, job.GateGuard)
}

// errGiveBackRevisionRead is the failed read of a profile revision.
var errGiveBackRevisionRead = errors.New("revision read failed")

// failingRevisions is a revision check whose store does not answer.
type failingRevisions struct{}

func (failingRevisions) Usable(context.Context, namespace.Name, string, int) error {
	return errGiveBackRevisionRead
}

// profileExecution is the evidence of a job that fixed revision 3 of a profile.
func profileExecution() job.Execution {
	origin := job.ProfileOrigin(testProfileID, 3, "sha256:"+strings.Repeat("ab", 32))

	e, err := job.NewExecution(origin, nil, job.DefaultOrigin())
	if err != nil {
		panic(err)
	}

	return e
}

// matches reports whether err is the error that the claimer returns for the case.
func (tc giveBackCase) matches(err error) bool {
	if tc.text != "" {
		return err != nil && strings.Contains(err.Error(), tc.text)
	}

	return errors.Is(err, tc.cause)
}

func giveBackCases() []giveBackCase {
	runnable := func(unit identity.Object, held namespace.Namespace) job.Job {
		j := claimerJob(unit, held.ID)
		j.ID = "job-1"
		j.State = job.StateDispatched
		j.Phases[0].Operation = "op-1"

		return j
	}

	return []giveBackCase{
		{
			name: "job read", code: job.GiveBackJobUnread, cause: errGiveBackJobRead, text: "",
			build: func(identity.Object, namespace.Namespace) (job.Store, job.NamespaceReader, job.GateGuard) {
				return &failingJobs{Store: nil, j: jobIn(job.StateDispatched, nil), err: errGiveBackJobRead}, nil, nil
			},
		},
		{
			name:  "fence read",
			code:  job.GiveBackFenceUnread,
			cause: errGiveBackFenceRead,
			text:  "",
			build: func(unit identity.Object, held namespace.Namespace) (job.Store, job.NamespaceReader, job.GateGuard) {
				return &failingJobs{Store: nil, j: runnable(unit, held), err: nil},
					failingNamespaces{ns: held, err: errGiveBackFenceRead}, nil
			},
		},
		{
			name:  "gate read",
			code:  job.GiveBackGatesUnread,
			cause: errGiveBackGateRead,
			text:  "the gates of the unit cannot be read",
			build: func(unit identity.Object, held namespace.Namespace) (job.Store, job.NamespaceReader, job.GateGuard) {
				return &failingJobs{Store: nil, j: runnable(unit, held), err: nil},
					failingNamespaces{ns: held, err: nil}, failingGates{err: errGiveBackGateRead}
			},
		},
		{
			name:  "revision read",
			code:  job.GiveBackRevisionUnread,
			cause: errGiveBackRevisionRead,
			text:  "the server cannot read the profile revision of the job",
			build: func(unit identity.Object, held namespace.Namespace) (job.Store, job.NamespaceReader, job.GateGuard) {
				j := runnable(unit, held)
				j.Spec = j.Spec.WithExecution(profileExecution())

				return &failingJobs{Store: nil, j: j, err: nil},
					failingNamespaces{ns: held, err: nil}, jobtest.NoGates{}
			},
		},
	}
}

// newGiveBackClaimer returns the claimer of the case, with the auditor and the
// clock of the test.
func newGiveBackClaimer(
	t *testing.T, tc giveBackCase, a *serverAudit, clock *giveBackClock,
) (*job.DurableClaimer, *giveBackOps) {
	t.Helper()

	unit, held := claimerUnit(t)
	jobs, namespaces, gates := tc.build(unit, held)
	ops := &giveBackOps{Store: nil, mu: sync.Mutex{}, gives: 0, held: false, next: ""}

	ctr := claimdenial.New(clock.now)

	return job.NewClaimer(jobs, ops, namespaces, gates, job.WithRevisionCheck(failingRevisions{}),
		job.WithClaimerClock(clock.now), job.WithGiveBackAudit(a, ctr.Count, ctr.Drain)), ops
}

// pollGiveBacks polls n times and checks that each poll returns the error of
// the case.
func pollGiveBacks(t *testing.T, tc giveBackCase, c *job.DurableClaimer, n int) {
	t.Helper()

	for range n {
		if err := pollOnce(t, c); !tc.matches(err) {
			t.Fatalf("Claim = %v, want %v", err, tc.cause)
		}
	}
}

func pollOnce(t *testing.T, c *job.DurableClaimer) error {
	t.Helper()

	_, err := c.Claim(t.Context(), job.ClaimRequest{
		Owner: "runner-1", Kinds: []durable.Kind{"job.phase"}, MaxVersions: nil, Lease: time.Minute, Labels: nil,
	})

	return err
}

// TestGiveBackOnReadErrorWritesDeniedEntry proves that each give-back on a read
// error writes one denied entry that names the job and the cause, and that the
// claimer still gives the claim back and returns the cause. A test fails when
// the entry of its give-back is removed.
func TestGiveBackOnReadErrorWritesDeniedEntry(t *testing.T) {
	t.Parallel()

	for _, tc := range giveBackCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			a := &serverAudit{mu: sync.Mutex{}, entries: nil, failures: 0}
			clock := &giveBackClock{mu: sync.Mutex{}, at: claimerClock()}
			c, ops := newGiveBackClaimer(t, tc, a, clock)

			err := pollOnce(t, c)
			if !tc.matches(err) {
				t.Fatalf("Claim = %v, want %v", err, tc.cause)
			}

			if ops.given() != 1 {
				t.Fatalf("give-backs = %d, want 1", ops.given())
			}

			got := a.kept()
			if len(got) != 1 {
				t.Fatalf("entries = %d, want 1", len(got))
			}

			e := got[0]
			if e.Outcome != audit.OutcomeDenied || e.Namespace != audit.ServerScope ||
				e.Action != string(job.ActionRunnerClaim) || e.JobID != "job-1" || entryCode(&e) != tc.code ||
				entryCount(t, &e) != 1 {
				t.Fatalf("entry = %+v, want a denied runner:claim entry of job-1 with code %s and count 1", e, tc.code)
			}
		})
	}
}

// TestGiveBackBurstWritesOneEntryWithCount proves that a burst of polls that
// give back the same claim writes one entry in the window, and that the
// entries carry the count of every give-back: the flush writes the rest, and a
// poll in the next window carries the count of the window before it.
func TestGiveBackBurstWritesOneEntryWithCount(t *testing.T) {
	t.Parallel()

	const polls = 5

	for _, tc := range giveBackCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			a := &serverAudit{mu: sync.Mutex{}, entries: nil, failures: 0}
			clock := &giveBackClock{mu: sync.Mutex{}, at: claimerClock()}
			c, ops := newGiveBackClaimer(t, tc, a, clock)

			pollGiveBacks(t, tc, c, polls)

			if ops.given() != polls {
				t.Fatalf("give-backs = %d, want %d", ops.given(), polls)
			}

			if n := len(a.kept()); n != 1 {
				t.Fatalf("entries after the burst = %d, want 1", n)
			}

			c.FlushGiveBackAudit(t.Context())

			if n, total := len(a.kept()), a.counted(t); n != 2 || total != polls {
				t.Fatalf("after the flush: %d entries with %d give-backs, want 2 entries with %d", n, total, polls)
			}

			// A poll after the window writes a new entry, and no count is lost.
			clock.advance(2 * time.Minute)

			pollGiveBacks(t, tc, c, 1)

			if total := a.counted(t); total != polls+1 {
				t.Fatalf("give-backs in entries = %d, want %d", total, polls+1)
			}
		})
	}
}

// TestGiveBackKeepsCountWhenAppendFails proves that a failed append does not
// hide the give-back: the claim is still given back, and the next entry carries
// the count of the failed one.
func TestGiveBackKeepsCountWhenAppendFails(t *testing.T) {
	t.Parallel()

	tc := giveBackCases()[0]
	a := &serverAudit{mu: sync.Mutex{}, entries: nil, failures: 1}
	clock := &giveBackClock{mu: sync.Mutex{}, at: claimerClock()}
	c, ops := newGiveBackClaimer(t, tc, a, clock)

	for range 2 {
		if err := pollOnce(t, c); !tc.matches(err) {
			t.Fatalf("Claim = %v, want %v", err, tc.cause)
		}
	}

	if ops.given() != 2 {
		t.Fatalf("give-backs = %d, want 2", ops.given())
	}

	got := a.kept()
	if len(got) != 1 || entryCount(t, &got[0]) != 2 {
		t.Fatalf("entries = %+v, want one entry with count 2", got)
	}
}

// TestGiveBackWithoutAuditorStillGivesBack proves that a claimer with no
// give-back auditor keeps the old behavior.
func TestGiveBackWithoutAuditorStillGivesBack(t *testing.T) {
	t.Parallel()

	for _, tc := range giveBackCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			unit, held := claimerUnit(t)
			jobs, namespaces, gates := tc.build(unit, held)
			ops := &giveBackOps{Store: nil, mu: sync.Mutex{}, gives: 0, held: false, next: ""}
			c := job.NewClaimer(jobs, ops, namespaces, gates, job.WithRevisionCheck(failingRevisions{}),
				job.WithGiveBackAudit(nil, nil, nil))

			if err := pollOnce(t, c); !tc.matches(err) || ops.given() != 1 {
				t.Fatalf("Claim = %v after %d give-backs, want %v after 1", err, ops.given(), tc.cause)
			}

			c.FlushGiveBackAudit(t.Context())
		})
	}
}

// TestGiveBackWritesCountOfEarlierWindowOfOtherJob proves that the count of a
// job whose window ended goes out with the next give-back of any job: the
// counts of one job are not lost when no later give-back of that job comes.
func TestGiveBackWritesCountOfEarlierWindowOfOtherJob(t *testing.T) {
	t.Parallel()

	tc := giveBackCases()[0]
	a := &serverAudit{mu: sync.Mutex{}, entries: nil, failures: 0}
	clock := &giveBackClock{mu: sync.Mutex{}, at: claimerClock()}
	c, ops := newGiveBackClaimer(t, tc, a, clock)

	for range 3 {
		if err := pollOnce(t, c); !tc.matches(err) {
			t.Fatalf("Claim = %v, want %v", err, tc.cause)
		}
	}

	clock.advance(2 * time.Minute)

	ops.mu.Lock()
	ops.next = "job-2"
	ops.mu.Unlock()

	if err := pollOnce(t, c); !tc.matches(err) {
		t.Fatalf("Claim = %v, want %v", err, tc.cause)
	}

	if total := a.counted(t); total != 4 {
		t.Fatalf("give-backs in entries = %d, want 4", total)
	}
}

// TestGiveBackEntryPassesTheStore proves that the SQLite store accepts the
// entry of a give-back in the installation scope, and that the stored entry
// keeps the outcome, the job and the count.
func TestGiveBackEntryPassesTheStore(t *testing.T) {
	t.Parallel()

	st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	tc := giveBackCases()[0]
	unit, held := claimerUnit(t)
	jobs, namespaces, gates := tc.build(unit, held)
	ops := &giveBackOps{Store: nil, mu: sync.Mutex{}, gives: 0, held: false, next: ""}
	ctr := claimdenial.New(nil)
	c := job.NewClaimer(jobs, ops, namespaces, gates, job.WithGiveBackAudit(st, ctr.Count, ctr.Drain))

	pollGiveBacks(t, tc, c, 3)
	c.FlushGiveBackAudit(t.Context())

	last, ok, err := st.LastEntry(t.Context(), audit.ServerScope)
	if err != nil || !ok {
		t.Fatalf("LastEntry = %v, %v", ok, err)
	}

	if last.Outcome != audit.OutcomeDenied || last.JobID != "job-1" || entryCount(t, &last) != 2 {
		t.Fatalf("stored entry = %+v, want a denied entry of job-1 with count 2", last)
	}
}

// orderAudit records, for each append, the give-backs that happened before it
// and the time left on the context of the append.
type orderAudit struct {
	ops *giveBackOps

	mu    sync.Mutex
	given []int
	left  []time.Duration
}

// AppendServer implements audit.ServerStore.
func (a *orderAudit) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.given = append(a.given, a.ops.given())

	left := time.Duration(-1)
	if deadline, ok := ctx.Deadline(); ok {
		left = time.Until(deadline)
	}

	a.left = append(a.left, left)

	return e, nil
}

// TestGiveBackComesBeforeTheAudit proves that the claim is given back before
// the audit append starts, and that the append has a short timeout, so a slow
// audit store cannot hold the lease of the phase.
func TestGiveBackComesBeforeTheAudit(t *testing.T) {
	t.Parallel()

	const maxLeft = 5 * time.Second

	for _, tc := range giveBackCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			unit, held := claimerUnit(t)
			jobs, namespaces, gates := tc.build(unit, held)
			ops := &giveBackOps{Store: nil, mu: sync.Mutex{}, gives: 0, held: false, next: ""}
			a := &orderAudit{ops: ops, mu: sync.Mutex{}, given: nil, left: nil}
			ctr := claimdenial.New(nil)
			c := job.NewClaimer(jobs, ops, namespaces, gates, job.WithRevisionCheck(failingRevisions{}),
				job.WithGiveBackAudit(a, ctr.Count, ctr.Drain))

			if err := pollOnce(t, c); !tc.matches(err) {
				t.Fatalf("Claim = %v, want %v", err, tc.cause)
			}

			a.mu.Lock()
			defer a.mu.Unlock()

			if len(a.given) != 1 || a.given[0] != 1 {
				t.Fatalf("give-backs before the append = %v, want [1]", a.given)
			}

			if a.left[0] <= 0 || a.left[0] > maxLeft {
				t.Fatalf("time left on the append = %v, want at most %v", a.left[0], maxLeft)
			}
		})
	}
}
