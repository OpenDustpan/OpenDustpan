package workspace_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// refuse registers a claim of job on the addresses and returns the overlap
// error. It fails the test when the registry accepts the claim.
func (f *claimFixture) refuse(
	t *testing.T, r *workspace.ClaimRegistry, job string, addresses ...string,
) *workspace.OverlapError {
	t.Helper()

	_, err := r.Register(t.Context(), &workspace.RegisterClaimRequest{
		ViaJobToken: false,
		Audit:       claimAudit(),
		WorkspaceID: f.ws,
		Base:        f.base,
		Addresses:   addresses,
		Principal:   "ada",
		JobID:       job,
		Replace:     false,
		Trigger:     "",
	}, f.fence)

	overlap, _ := errors.AsType[*workspace.OverlapError](err)
	if overlap == nil {
		t.Fatalf("register of %s = %v, want an overlap error", job, err)
	}

	return overlap
}

// TestClaimRefusedStored proves that an overlap commits a refused claim, and
// that the error names the blocker, the address and the stored claim.
func TestClaimRefusedStored(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	r := f.registry()

	first := f.register(t, r, "job-1", "aws_instance.a", "aws_instance.b")
	overlap := f.refuse(t, r, "job-2", "aws_instance.b", "aws_instance.z")

	if overlap.Blocker != first.ID || overlap.Address != "aws_instance.b" {
		t.Fatalf("overlap = %+v, want blocker %s at aws_instance.b", overlap, first.ID)
	}

	got := f.list(t, r)
	if len(got) != 2 {
		t.Fatalf("list holds %d claims, want the accepted and the refused claim", len(got))
	}

	refused := got[1]
	if refused.State != workspace.ClaimRefused || refused.BlockerID != first.ID ||
		refused.OverlapAddress != "aws_instance.b" || refused.JobID != "job-2" ||
		!refused.LeaseEndsAt.IsZero() || !refused.EndedAt.IsZero() {
		t.Fatalf("refused claim = %+v, want a refused claim of job-2 with no lease and no end", refused)
	}

	if overlap.Refused.ID != refused.ID {
		t.Fatalf("overlap.Refused = %+v, want the stored claim %s", overlap.Refused, refused.ID)
	}
}

// TestClaimRefusedRetry proves that a retry of a refused job gets the stored
// refused claim, and stores no second claim.
func TestClaimRefusedRetry(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	r := f.registry()

	f.register(t, r, "job-1", "aws_instance.a")

	first := f.refuse(t, r, "job-2", "aws_instance.a")

	if again := f.refuse(t, r, "job-2", "aws_instance.a"); again.Refused.ID != first.Refused.ID {
		t.Fatalf("retry refused claim = %s, want %s", again.Refused.ID, first.Refused.ID)
	}

	if got := f.list(t, r); len(got) != 2 {
		t.Fatalf("list holds %d claims after the retry, want 2", len(got))
	}
}

// TestClaimRefusedEmptyJobStoresNothing proves that a claim with no job, the
// claim of the local wrapper, stores no refused claim.
func TestClaimRefusedEmptyJobStoresNothing(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	r := f.registry()

	f.register(t, r, "job-1", "aws_instance.a")

	overlap := f.refuse(t, r, "", "aws_instance.a")
	if overlap.Refused.State != "" {
		t.Fatalf("overlap.Refused = %+v, want the zero claim", overlap.Refused)
	}

	if got := f.list(t, r); len(got) != 1 {
		t.Fatalf("list holds %d claims, want 1", len(got))
	}
}

// TestClaimRefusedNotInAcceptedSet proves that a refused claim blocks no later
// claim, and that the end of its job or the end of the lease sweep leaves it
// refused.
func TestClaimRefusedNotInAcceptedSet(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	r := f.registry()

	first := f.register(t, r, "job-1", "aws_instance.a")

	if overlap := f.refuse(t, r, "job-2", "aws_instance.a"); overlap.Blocker != first.ID {
		t.Fatalf("blocker = %s, want %s", overlap.Blocker, first.ID)
	}

	// The refused claim holds aws_instance.a, and the next overlap still
	// names the accepted claim.
	if overlap := f.refuse(t, r, "job-3", "aws_instance.a"); overlap.Blocker != first.ID {
		t.Fatalf("blocker = %s, want the accepted claim %s", overlap.Blocker, first.ID)
	}

	now := time.UnixMilli(1_700_000_000_000).UTC()

	if n, err := r.ReleaseByJob(t.Context(), f.fence, "job-2", now); err != nil || n != 0 {
		t.Fatalf("release of the refused job = %d, %v, want 0", n, err)
	}

	if n, err := r.ExpireLeases(t.Context(), f.fence, 10); err != nil || n != 0 {
		t.Fatalf("expire = %d, %v, want 0", n, err)
	}

	if n, err := r.ReleaseByJob(t.Context(), f.fence, "job-1", now); err != nil || n != 1 {
		t.Fatalf("release of the blocker = %d, %v, want 1", n, err)
	}

	// The blocker ended: a new job takes the address, and job-2 stays refused.
	second := f.register(t, r, "job-4", "aws_instance.a")
	if second.State != workspace.ClaimAccepted {
		t.Fatalf("claim after the blocker ended = %q, want accepted", second.State)
	}

	if again := f.refuse(t, r, "job-2", "aws_instance.a"); again.Refused.State != workspace.ClaimRefused {
		t.Fatalf("retry of the refused job = %+v, want the stored refused claim", again.Refused)
	}
}

// TestClaimRefusedAudit proves that the refusal writes one audit entry in the
// transaction of the stored claim, with both claim IDs, the job ID, the address
// and the server as actor, and that a retry writes no second entry.
func TestClaimRefusedAudit(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	r := f.registry()

	first := f.register(t, r, "job-1", "aws_instance.a")
	overlap := f.refuse(t, r, "job-2", "aws_instance.a")

	if again := f.refuse(t, r, "job-2", "aws_instance.a"); again.Refused.ID != overlap.Refused.ID {
		t.Fatalf("retry = %+v, want the refused claim %s", again.Refused, overlap.Refused.ID)
	}

	entries := f.store.Entries()
	if len(entries) != 2 {
		t.Fatalf("store holds %d audit entries, want 1 accept and 1 refusal", len(entries))
	}

	entry := entries[1]
	if entry.Subject != history.ServerSubject || entry.PrincipalKind != audit.PrincipalKindService ||
		entry.ObjectID != overlap.Refused.ID || entry.JobID != "job-2" {
		t.Fatalf("refusal entry = %+v, want the server as actor and the refused claim", entry)
	}

	var text strings.Builder

	text.WriteString(entry.Reason)

	for i := range entry.Changes {
		text.WriteString(" " + entry.Changes[i].Key + "=" + entry.Changes[i].New)
	}

	for _, want := range []string{first.ID, overlap.Refused.ID, "aws_instance.a"} {
		if !strings.Contains(text.String(), want) {
			t.Fatalf("refusal entry %q lacks %q", text.String(), want)
		}
	}
}

// TestClaimRefusalEntryLongAddress proves that the refusal entry of an
// address of the longest length has a valid reason: the address is in a
// change, not in the reason, which holds at most audit.MaxReasonLen code
// points.
func TestClaimRefusalEntryLongAddress(t *testing.T) {
	t.Parallel()

	address := "aws_instance." + strings.Repeat("a", 1_000)

	var c workspace.Claim

	c.ID, c.BlockerID, c.JobID, c.OverlapAddress = "clm-c", "clm-a", "job-2", address

	entry, err := workspace.ClaimRefusalEntry("acme", "network", &c, time.Unix(0, 0))
	if err != nil {
		t.Fatalf("refusal entry: %v", err)
	}

	if err = audit.ValidateReason(entry.Reason); err != nil {
		t.Fatalf("reason of the refusal entry = %v, want valid", err)
	}

	if !slices.ContainsFunc(entry.Changes, func(ch audit.Change) bool {
		return ch.Key == "overlapAddress" && ch.New == address
	}) {
		t.Fatalf("changes = %+v, want the address", entry.Changes)
	}
}

// TestClaimRefusedInMemoryStore proves that the in-memory store accepts a
// refused claim and refuses a malformed one.
func TestClaimRefusedInMemoryStore(t *testing.T) {
	t.Parallel()

	good := workspace.Claim{
		ID: "clm-r", WorkspaceID: "ws-1", Base: "sv-1", Addresses: []string{"a"}, Principal: "ada", JobID: "job-2",
		Trigger: "", State: workspace.ClaimRefused, BlockerID: "clm-1", OverlapAddress: "a",
		StartedAt: time.UnixMilli(1_700_000_000_000).UTC(), EndedAt: time.Time{}, LeaseEndsAt: time.Time{},
		RenewedAt: time.Time{},
	}

	if err := workspace.ValidateNewClaim(good); err != nil {
		t.Fatalf("valid refused claim = %v, want nil", err)
	}

	for name, mutate := range map[string]func(c *workspace.Claim){
		"no blocker":        func(c *workspace.Claim) { c.BlockerID = "" },
		"no address":        func(c *workspace.Claim) { c.OverlapAddress = "" },
		"no job":            func(c *workspace.Claim) { c.JobID = "" },
		"lease":             func(c *workspace.Claim) { c.LeaseEndsAt = c.StartedAt.Add(time.Minute) },
		"end time":          func(c *workspace.Claim) { c.EndedAt = c.StartedAt },
		"accepted blocker":  func(c *workspace.Claim) { c.State = workspace.ClaimAccepted },
		"address not a set": func(c *workspace.Claim) { c.OverlapAddress = "b" },
	} {
		bad := good
		bad.Addresses = slices.Clone(good.Addresses)
		mutate(&bad)

		if err := workspace.ValidateNewClaim(bad); !errors.Is(err, workspace.ErrClaimInvalid) {
			t.Fatalf("%s: ValidateNewClaim = %v, want ErrClaimInvalid", name, err)
		}
	}
}

// TestClaimApplyClaim proves the apply check of a job: an accepted claim
// passes, a refused claim answers the overlap, and an ended claim or no claim
// answers ErrClaimRequired.
func TestClaimApplyClaim(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	r := f.registry()

	first := f.register(t, r, "job-1", "aws_instance.a")

	if overlap := f.refuse(t, r, "job-2", "aws_instance.a"); overlap.Blocker != first.ID {
		t.Fatalf("blocker = %s, want %s", overlap.Blocker, first.ID)
	}

	if err := r.ApplyClaim(t.Context(), f.ws, "job-1"); err != nil {
		t.Fatalf("apply with an accepted claim = %v, want nil", err)
	}

	err := r.ApplyClaim(t.Context(), f.ws, "job-2")

	overlap, _ := errors.AsType[*workspace.OverlapError](err)
	if overlap == nil || overlap.Blocker != first.ID || overlap.Address != "aws_instance.a" {
		t.Fatalf("apply with a refused claim = %v, want the overlap of %s", err, first.ID)
	}

	if err = r.ApplyClaim(t.Context(), f.ws, "job-9"); !errors.Is(err, workspace.ErrClaimRequired) {
		t.Fatalf("apply with no claim = %v, want ErrClaimRequired", err)
	}

	if err = r.ApplyClaim(t.Context(), f.ws, ""); !errors.Is(err, workspace.ErrClaimRequired) {
		t.Fatalf("apply with no job = %v, want ErrClaimRequired", err)
	}

	now := time.UnixMilli(1_700_000_000_000).UTC()
	if _, relErr := r.ReleaseByJob(t.Context(), f.fence, "job-1", now); relErr != nil {
		t.Fatalf("release: %v", relErr)
	}

	if err = r.ApplyClaim(t.Context(), f.ws, "job-1"); !errors.Is(err, workspace.ErrClaimRequired) {
		t.Fatalf("apply with an ended claim = %v, want ErrClaimRequired", err)
	}
}
