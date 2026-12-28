package workspace

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// TestLiveStrictClaimHostile sends claims that hold nothing straight to
// liveStrictClaim. A claim that wrongly holds the workspace blocks each write.
func TestLiveStrictClaimHostile(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_000_000)

	for name, tc := range map[string]struct {
		change func(c *Claim)
		holds  bool
	}{
		"a live strict claim":   {func(*Claim) {}, true},
		"no case":               {func(c *Claim) { c.StrictCase = StrictNone }, false},
		"a refused claim":       {func(c *Claim) { c.State = ClaimRefused }, false},
		"an ended claim":        {func(c *Claim) { c.State = ClaimEnded }, false},
		"a lease that ended":    {func(c *Claim) { c.LeaseEndsAt = now }, false},
		"another workspace":     {func(c *Claim) { c.WorkspaceID = "ws-2" }, false},
		"a claim with no state": {func(c *Claim) { c.State = "" }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var c Claim

			c.ID, c.WorkspaceID, c.JobID = "clm-1", "ws-1", "job-a"
			c.State, c.StrictCase = ClaimAccepted, StrictDataSource
			tc.change(&c)

			if got := liveStrictClaim([]Claim{c}, "ws-1", now); (got != nil) != tc.holds {
				t.Fatalf("liveStrictClaim = %+v, want a holder: %t", got, tc.holds)
			}
		})
	}
}

// TestCheckStrictCurrentHostile sends current versions that are not of the claim
// straight to checkStrictCurrent.
func TestCheckStrictCurrentHostile(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		claimJob, curJob string
		curWorkspace     ID
		cur              StateVersionID
		want             error
	}{
		"the base":                       {"job-a", "", "ws-1", "sv-base", nil},
		"a version of the job":           {"job-a", "job-a", "ws-1", "sv-2", nil},
		"a version of another job":       {"job-a", "job-b", "ws-1", "sv-2", ErrBaseSuperseded},
		"no job on both sides":           {"", "", "ws-1", "sv-2", ErrBaseSuperseded},
		"the base in another workspace":  {"job-a", "", "ws-2", "sv-base", ErrBaseSuperseded},
		"the job in another workspace":   {"job-a", "job-a", "ws-2", "sv-2", ErrBaseSuperseded},
		"a version with no job at all":   {"job-a", "", "ws-1", "sv-2", ErrBaseSuperseded},
		"no current version of any kind": {"job-a", "", "", "", ErrBaseSuperseded},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var (
				c   Claim
				cur StateVersion
			)

			c.WorkspaceID, c.JobID, c.Base = "ws-1", tc.claimJob, "sv-base"
			cur.ID, cur.Workspace, cur.Origin.Job = tc.cur, tc.curWorkspace, tc.curJob

			if err := checkStrictCurrent(&c, &cur); !errors.Is(err, tc.want) {
				t.Fatalf("checkStrictCurrent = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestCheckStrictDocsLineage proves that a base and a current state of two
// lineages are refused, although the upload has the lineage of the current one.
func TestCheckStrictDocsLineage(t *testing.T) {
	t.Parallel()

	doc := func(lineage string) map[string]any {
		return map[string]any{"serial": json.Number("1"), "lineage": lineage}
	}

	var cm claimMerge

	cm.baseSerial = 1

	docs := mergeDocs{base: doc("l1"), cur: doc("l2"), own: nil}
	if err := checkStrictDocs(cm, docs, doc("l2")); err == nil {
		t.Fatal("checkStrictDocs = nil, want a refusal of the two lineages")
	}

	docs.base = doc("l2")
	if err := checkStrictDocs(cm, docs, doc("l2")); err != nil {
		t.Fatalf("checkStrictDocs with one lineage = %v", err)
	}
}

// TestSplitResourcesInstanceShapes proves that a resource whose instances cannot
// be read is refused, so no instance is missing from the check of the claim.
func TestSplitResourcesInstanceShapes(t *testing.T) {
	t.Parallel()

	doc := map[string]any{"resources": []any{map[string]any{
		"mode": "managed", "type": "null_resource", "name": "a", "instances": []any{"not an object"},
	}}}

	if _, err := splitResources(doc); !errors.Is(err, errBadState) {
		t.Fatalf("splitResources = %v, want errBadState", err)
	}
}

// TestHeldWorkspaceIsARejectedWrite proves that a write that the finalize refuses
// for a strict claim counts as not written, so the service removes its blob.
func TestHeldWorkspaceIsARejectedWrite(t *testing.T) {
	t.Parallel()

	if !rejected(&WholeUnitHeldError{Claim: "clm-1", Job: "job-a", Case: StrictDataSource}) {
		t.Fatal("rejected = false, want true")
	}
}

// TestJobHoldsHostile proves that a write with no job never passes as the job of
// a claim, also when a damaged claim has no job.
func TestJobHoldsHostile(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		claim, job string
		want       bool
	}{
		"the job of the claim": {"job-a", "job-a", true},
		"another job":          {"job-a", "job-b", false},
		"no job":               {"job-a", "", false},
		"no job on both sides": {"", "", false},
	} {
		var c Claim

		c.JobID = tc.claim

		if got := jobHolds(&c, tc.job); got != tc.want {
			t.Errorf("%s: jobHolds = %t, want %t", name, got, tc.want)
		}
	}
}

// TestClaimHolderSerial checks the stored fields before the registry drops
// them from the copy it uses to validate the original registration.
func TestClaimHolderSerial(t *testing.T) {
	t.Parallel()

	var c Claim
	c.ID, c.WorkspaceID, c.Base, c.Principal = "clm-1", "ws-1", "sv-1", "ada"
	c.Addresses, c.State = []string{"aws_instance.a"}, ClaimAccepted
	c.JobID, c.PlanID = "job-1", "pln-1"
	serial := int64(0)
	c.LastClientSerial = &serial

	if err := checkClaimHolders([]Claim{c}, c.WorkspaceID); err != nil {
		t.Fatalf("job with serial zero: %v", err)
	}

	serial = -1
	if err := checkClaimHolders([]Claim{c}, c.WorkspaceID); !errors.Is(err, ErrClaimInvalid) {
		t.Fatalf("negative serial = %v, want ErrClaimInvalid", err)
	}

	serial = 1
	c.JobID, c.PlanID, c.LeaseEndsAt = "", "", time.Unix(100, 0)
	if err := checkClaimHolders([]Claim{c}, c.WorkspaceID); !errors.Is(err, ErrClaimInvalid) {
		t.Fatalf("wrapper with a serial = %v, want ErrClaimInvalid", err)
	}

	c.LastClientSerial = nil
	if err := checkClaimHolders([]Claim{c}, c.WorkspaceID); err != nil {
		t.Fatalf("wrapper without a serial: %v", err)
	}
}
