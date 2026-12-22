package job_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// oneNamespace is a job.NamespaceReader that answers ns for every name.
type oneNamespace struct {
	ns namespace.Namespace
}

// GetNamespace implements job.NamespaceReader.
func (o oneNamespace) GetNamespace(context.Context, namespace.Name) (namespace.Namespace, error) {
	return o.ns, nil
}

// errReachedWrite is the error of a write that a claimer makes after a check
// that did not refuse the job. A test that expects the refusal then fails
// with this error, not with a panic.
var errReachedWrite = errors.New("the claimer reached a write")

// oneJob is a job.Store that answers Get with j, and Apply with
// errReachedWrite. Any other method of the port panics on the nil embedded
// interface, which proves the claimer reads nothing else.
type oneJob struct {
	job.Store

	j job.Job
}

// Get implements job.Store.
func (o *oneJob) Get(context.Context, job.ID) (job.Job, error) {
	return o.j, nil
}

// Apply implements job.Store.
func (o *oneJob) Apply(context.Context, job.Change, namespace.Fence, []audit.Entry) (job.Job, error) {
	return job.Job{}, errReachedWrite
}

// noOperations is a durable.Store whose Extend returns errReachedWrite. Any
// other method of the port panics on the nil embedded interface.
type noOperations struct {
	durable.Store
}

// Extend implements durable.Store.
func (noOperations) Extend(context.Context, durable.Claim, time.Duration) (durable.Claim, error) {
	return durable.Claim{}, errReachedWrite
}

// claimerUnit returns the unit of the tests and the namespace that holds it,
// with its own ID.
func claimerUnit(t *testing.T) (identity.Object, namespace.Namespace) {
	t.Helper()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatalf("UnitObject: %v", err)
	}

	return unit, namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: time.Time{}, Name: "acme", PrimaryInstallation: "",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
}

// claimerClock returns the time of the injected clock of the claimer.
func claimerClock() time.Time {
	return time.Date(2031, time.March, 4, 5, 6, 7, 0, time.UTC)
}

// claimerJob returns a running job of unit that names the namespace id.
func claimerJob(unit identity.Object, id namespace.ID) job.Job {
	j := phaseJob(unit, job.StateRunning, 0, time.Time{})
	j.NamespaceID = id

	return j
}

// claimerClaim returns the claim of the first phase of j, held by runnerOne.
func claimerClaim(j *job.Job, at time.Time) job.PhaseClaim {
	return job.PhaseClaim{
		Job: j.ID, Phase: 0,
		Claim: durable.Claim{Operation: "op-1", Owner: "runner-1", Token: 1, ExpiresAt: at.Add(time.Hour)},
		Fence: namespace.Fence{Namespace: "acme", FailoverVersion: 1},
	}
}

// claimerID is one ID of a job that does not name the namespace that holds
// its unit.
type claimerID struct {
	name string
	id   namespace.ID
}

// claimerIDs returns the IDs of a job that does not name the namespace that
// holds its unit, and the empty ID.
func claimerIDs() []claimerID {
	return []claimerID{
		{name: "another namespace ID", id: namespace.NewID()},
		{name: "no namespace ID", id: ""},
	}
}

// TestRunningRefusesAnotherNamespaceID proves that the end path refuses a job
// that names another namespace ID than the namespace that holds the name of
// its namespace, or no ID at all: the end of its phase is a lost claim. The
// claim-time check of fence, the check of checkFence and the fence check of
// the store are the other layers.
func TestRunningRefusesAnotherNamespaceID(t *testing.T) {
	t.Parallel()

	unit, held := claimerUnit(t)
	at := claimerClock()

	for _, tt := range claimerIDs() {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			j := claimerJob(unit, tt.id)

			c := job.NewClaimer(
				&oneJob{Store: nil, j: j}, noOperations{Store: nil}, oneNamespace{ns: held}, nil,
				job.WithClaimerClock(func() time.Time { return at }),
			)

			err := c.Release(t.Context(), claimerClaim(&j, at), job.ReleaseGiveBack)
			if !errors.Is(err, job.ErrClaimLost) || !errors.Is(err, durable.ErrClaimLost) {
				t.Fatalf("Release = %v, want ErrClaimLost", err)
			}
		})
	}
}

// blockStore is a job.Store that answers Get with j and checks each audit
// entry of Apply as the real store does. It records the last change.
type blockStore struct {
	job.Store

	j       job.Job
	applied bool
	reason  string
	entries []audit.Entry
}

// Get implements job.Store.
func (b *blockStore) Get(context.Context, job.ID) (job.Job, error) {
	return b.j, nil
}

// Apply implements job.Store.
func (b *blockStore) Apply(
	_ context.Context, c job.Change, _ namespace.Fence, entries []audit.Entry,
) (job.Job, error) {
	for i := range entries {
		if err := entries[i].Validate(); err != nil {
			return job.Job{}, err
		}
	}

	b.applied = true
	b.reason = c.Reason
	b.entries = entries

	return b.j, nil
}

// blockClaimer returns a claimer over a store with a running job.
func blockClaimer(t *testing.T) (*job.DurableClaimer, *blockStore) {
	t.Helper()

	unit, held := claimerUnit(t)
	at := claimerClock()
	store := &blockStore{
		Store: nil, j: claimerJob(unit.WithUnitID("unt-1"), held.ID), applied: false, reason: "", entries: nil,
	}

	return job.NewClaimer(
		store, noOperations{Store: nil}, oneNamespace{ns: held}, nil,
		job.WithClaimerClock(func() time.Time { return at }),
	), store
}

// TestBlockWithHostileAddress proves that Block ends the job as blocked for
// any address: the reason holds the fixed text and a bounded safe form of the
// address, and the audit entry is accepted.
func TestBlockWithHostileAddress(t *testing.T) {
	t.Parallel()

	for name, address := range map[string]string{
		"1024 bytes":          strings.Repeat("a", 1024),
		"460 characters":      strings.Repeat("é", 460),
		"bidirectional mark":  "aws_instance.a" + string(rune(0x202e)) + "b",
		"NUL":                 "aws_instance.a\x00b",
		"CR and LF":           "aws_instance.a\r\nb",
		"format character":    "aws_instance.a" + string(rune(0x200b)) + "b",
		"invalid UTF-8 bytes": "aws_instance.a\xff\xfeb",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c, store := blockClaimer(t)
			fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}

			err := c.Block(t.Context(), "job-1", "clm-1", address, fence)
			if err != nil {
				t.Fatalf("Block = %v, want nil", err)
			}

			wantSafeReason(t, store, address)
		})
	}
}

// wantSafeReason fails the test unless store holds a blocked job whose reason
// is a valid audit reason with the fixed text and no long raw address.
func wantSafeReason(t *testing.T, store *blockStore, address string) {
	t.Helper()

	if !store.applied {
		t.Fatal("Block did not end the job")
	}

	if err := audit.ValidateReason(store.reason); err != nil {
		t.Fatalf("reason %q is not valid: %v", store.reason, err)
	}

	if !strings.HasPrefix(store.reason, "claim clm-1 overlaps ") {
		t.Fatalf("reason = %q, want the fixed text", store.reason)
	}

	if strings.Contains(store.reason, address) && len(address) > 64 {
		t.Fatalf("reason holds the raw address: %q", store.reason)
	}

	// The cut at 64 characters: the address part is at most 64 characters and
	// the marker, whatever the address and the 500 character bound hold.
	shown := strings.TrimPrefix(store.reason, "claim clm-1 overlaps ")
	if n := utf8.RuneCountInString(shown); n > 64+len("...") {
		t.Fatalf("address part of the reason has %d characters, want at most 67: %q", n, shown)
	}

	if utf8.RuneCountInString(address) > 64 && !strings.HasSuffix(shown, "...") {
		t.Fatalf("address part %q of a long address has no cut marker", shown)
	}
}

// TestBlockReasonBoundedTo500 proves that Block bounds Job.Reason to the 500
// characters of the audit reason limit: a blocker claim ID that makes the text
// longer gives the first 500 characters, not the fixed text and not an error.
// The cut at 64 characters of the address is the other layer and does not
// bound the blocker claim ID.
func TestBlockReasonBoundedTo500(t *testing.T) {
	t.Parallel()

	c, store := blockClaimer(t)
	blocker := "clm-" + strings.Repeat("b", 600)

	fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}

	err := c.Block(t.Context(), "job-1", blocker, "aws_instance.a", fence)
	if err != nil {
		t.Fatalf("Block = %v, want nil", err)
	}

	if !store.applied {
		t.Fatal("Block did not end the job")
	}

	if n := utf8.RuneCountInString(store.reason); n != audit.MaxReasonLen {
		t.Fatalf("reason has %d characters, want %d", n, audit.MaxReasonLen)
	}

	if !strings.HasPrefix(store.reason, "claim clm-bbbb") {
		t.Fatalf("reason = %q, want the first characters of the text, not the fixed text", store.reason)
	}

	if len(store.entries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(store.entries))
	}
}

// TestBlockReasonFixedTextFallback proves that a reason that the audit log
// refuses becomes the fixed text alone: a blocker claim ID with a control
// character gives the fixed text as Job.Reason and an accepted audit entry,
// and Block does not fail.
func TestBlockReasonFixedTextFallback(t *testing.T) {
	t.Parallel()

	c, store := blockClaimer(t)

	fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}

	err := c.Block(t.Context(), "job-1", "clm-\x01x", "aws_instance.a", fence)
	if err != nil {
		t.Fatalf("Block = %v, want nil", err)
	}

	if !store.applied || store.reason != "claim overlaps another claim" {
		t.Fatalf("applied = %v, reason = %q, want the fixed text", store.applied, store.reason)
	}

	if len(store.entries) != 1 {
		t.Fatalf("audit entries = %d, want 1 accepted entry", len(store.entries))
	}
}

// TestBlockRefusesStaleFence proves that Block refuses a stale fence and
// changes nothing. The job store and the namespace check the fence too.
func TestBlockRefusesStaleFence(t *testing.T) {
	t.Parallel()

	c, store := blockClaimer(t)

	err := c.Block(t.Context(), "job-1", "clm-1", "aws_instance.a", namespace.Fence{
		Namespace: "acme", FailoverVersion: 2,
	})
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("Block = %v, want ErrFenced", err)
	}

	if store.applied {
		t.Fatal("Block changed the job with a stale fence")
	}
}

// TestBlockForCase proves that a block for a strict case names the blocker and
// the safe form of the case, and refuses a block that names nothing.
func TestBlockForCase(t *testing.T) {
	t.Parallel()

	fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}

	for name, tc := range map[string]struct {
		blocker, strictCase, want string
		err                       error
	}{
		"a case":         {"clm-1", "data-source", "takes turns with claim clm-1, case data-source", nil},
		"a hostile case": {"clm-1", "a\nb", "takes turns with claim clm-1, case a?b", nil},
		"no case":        {"clm-1", "", "", job.ErrInvalid},
		"no blocker":     {"", "data-source", "", job.ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c, store := blockClaimer(t)

			err := c.BlockForCase(t.Context(), "job-1", tc.blocker, tc.strictCase, fence)
			if !errors.Is(err, tc.err) {
				t.Fatalf("BlockForCase = %v, want %v", err, tc.err)
			}

			if got := store.reason; got != tc.want {
				t.Fatalf("reason = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestBlockRefusesEmptyBlockerOrAddress proves that Block refuses an empty
// blocker ID or address and changes nothing.
func TestBlockRefusesEmptyBlockerOrAddress(t *testing.T) {
	t.Parallel()

	for name, in := range map[string][2]string{
		"empty blocker": {"", "aws_instance.a"}, "empty address": {"clm-1", ""}, "both empty": {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c, store := blockClaimer(t)

			err := c.Block(t.Context(), "job-1", in[0], in[1], namespace.Fence{Namespace: "acme", FailoverVersion: 1})
			if !errors.Is(err, job.ErrInvalid) {
				t.Fatalf("Block = %v, want ErrInvalid", err)
			}

			if store.applied {
				t.Fatal("Block changed the job")
			}
		})
	}
}

// TestRenewRefusesAnotherNamespaceID proves that the renewal path refuses a
// job that names another namespace ID than the namespace that holds the name
// of its namespace, or no ID at all: the renewal of its claim is a lost
// claim. The claim-time check of fence, the check of running and the fence
// check of the store are the other layers.
func TestRenewRefusesAnotherNamespaceID(t *testing.T) {
	t.Parallel()

	unit, held := claimerUnit(t)
	at := claimerClock()

	for _, tt := range claimerIDs() {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			j := claimerJob(unit, tt.id)

			c := job.NewClaimer(
				&oneJob{Store: nil, j: j}, noOperations{Store: nil}, oneNamespace{ns: held}, nil,
				job.WithClaimerClock(func() time.Time { return at }),
			)

			if _, err := c.Renew(t.Context(), claimerClaim(&j, at), time.Minute); !errors.Is(err, job.ErrClaimLost) ||
				!errors.Is(err, durable.ErrClaimLost) {
				t.Fatalf("Renew = %v, want ErrClaimLost", err)
			}
		})
	}
}
