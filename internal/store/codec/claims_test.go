package codec_test

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// TestClaimFromRowRefusesDamagedRows sends damaged rows straight to the
// codec, as a database of another version of the schema would give them: a
// row that the store cannot read is an error, never an empty claim.
func TestClaimFromRowRefusesDamagedRows(t *testing.T) {
	t.Parallel()

	good := codec.ClaimRow{
		ID: "clm-1", WorkspaceID: "ws-1", Base: "sv-1", Addresses: `["a","b"]`, Principal: "ada", JobID: "job-1",
		TriggerName: "", State: "accepted", StartedAtMs: 1_700_000_000_000, EndedAtMs: 0,
		LeaseEndsAtMs: 0, RenewedAtMs: 0, BlockerID: "", OverlapAddress: "",
		StrictCase: "", RefusalCase: "", PlanID: "pln-1", NoState: false,
	}

	claim, err := codec.ClaimFromRow(good)
	if err != nil {
		t.Fatalf("good row = %v", err)
	}

	if claim.State != workspace.ClaimAccepted || len(claim.Addresses) != 2 || !claim.EndedAt.IsZero() {
		t.Fatalf("claim = %+v, want an accepted claim with two addresses and no end time", claim)
	}

	wrapper := good
	wrapper.PlanID = ""
	wrapper.JobID, wrapper.LeaseEndsAtMs, wrapper.RenewedAtMs = "", 1_700_000_090_000, 1_700_000_030_000

	got, err := codec.ClaimFromRow(wrapper)
	if err != nil || got.LeaseEndsAt.UnixMilli() != wrapper.LeaseEndsAtMs ||
		got.RenewedAt.UnixMilli() != wrapper.RenewedAtMs {
		t.Fatalf("wrapper row = %+v, %v, want its lease and renewal time", got, err)
	}

	for _, c := range []struct {
		name   string
		mutate func(r *codec.ClaimRow)
	}{
		{"unknown state", func(r *codec.ClaimRow) { r.State = "pending" }},
		{"empty state", func(r *codec.ClaimRow) { r.State = "" }},
		{"null addresses", func(r *codec.ClaimRow) { r.Addresses = "null" }},
		{"addresses that are no array", func(r *codec.ClaimRow) { r.Addresses = `{"a":1}` }},
		{"addresses of numbers", func(r *codec.ClaimRow) { r.Addresses = `[1,2]` }},
		{"text that is no JSON", func(r *codec.ClaimRow) { r.Addresses = "a,b" }},
		{"empty set", func(r *codec.ClaimRow) { r.Addresses = "[]" }},
		{"empty address", func(r *codec.ClaimRow) { r.Addresses = `[""]` }},
		{"unsorted set", func(r *codec.ClaimRow) { r.Addresses = `["b","a"]` }},
		{"duplicate address", func(r *codec.ClaimRow) { r.Addresses = `["a","a"]` }},
		{"untrimmed address", func(r *codec.ClaimRow) { r.Addresses = `[" a"]` }},
		{"address too long", func(r *codec.ClaimRow) { r.Addresses = `["` + strings.Repeat("a", 1025) + `"]` }},
		{"oversize set", func(r *codec.ClaimRow) { r.Addresses = oversizeSet() }},
		{"accepted claim with an end time", func(r *codec.ClaimRow) { r.EndedAtMs = 1 }},
		{"ended claim with no end time", func(r *codec.ClaimRow) { r.State = "ended"; r.EndedAtMs = 0 }},
		{"empty principal", func(r *codec.ClaimRow) { r.Principal = "" }},
		{"empty base", func(r *codec.ClaimRow) { r.Base = "" }},
		{"empty base with the mark on a claim with addresses", func(r *codec.ClaimRow) {
			r.Base, r.NoState = "", true
		}},
		{"whole claim with an address", func(r *codec.ClaimRow) { r.StrictCase = "whole-workspace" }},
		{"whole claim with no base and no mark", func(r *codec.ClaimRow) {
			r.StrictCase, r.Addresses, r.Base = "whole-workspace", "[]", ""
		}},
		{"whole claim with a base and the mark", func(r *codec.ClaimRow) {
			r.StrictCase, r.Addresses, r.NoState = "whole-workspace", "[]", true
		}},
		{"whole claim with null addresses", func(r *codec.ClaimRow) {
			r.StrictCase, r.Addresses = "whole-workspace", "null"
		}},
		{"empty ID", func(r *codec.ClaimRow) { r.ID = "" }},
		{"empty workspace", func(r *codec.ClaimRow) { r.WorkspaceID = "" }},
		{"claim of a job with a lease", func(r *codec.ClaimRow) { r.LeaseEndsAtMs = 1 }},
		{"claim with no job and no lease", func(r *codec.ClaimRow) { r.JobID = "" }},
		{"unknown strict case", func(r *codec.ClaimRow) { r.StrictCase = "other" }},
		{"unknown refusal case", func(r *codec.ClaimRow) {
			r.State, r.BlockerID, r.RefusalCase = "refused", "clm-0", "other"
		}},
		{"accepted claim with a refusal case", func(r *codec.ClaimRow) { r.RefusalCase = "data-source" }},
		{"refused claim with an address and a case", func(r *codec.ClaimRow) {
			r.State, r.BlockerID, r.OverlapAddress, r.RefusalCase = "refused", "clm-0", "a", "data-source"
		}},
		{"claim of a job with no plan and no case", func(r *codec.ClaimRow) { r.PlanID = "" }},
		{"data source claim with no plan", func(r *codec.ClaimRow) { r.PlanID, r.StrictCase = "", "data-source" }},
		{"claim with no job and a plan", func(r *codec.ClaimRow) { r.JobID, r.LeaseEndsAtMs = "", 1 }},
		{"claim with no job and a case", func(r *codec.ClaimRow) {
			r.JobID, r.LeaseEndsAtMs, r.PlanID, r.StrictCase = "", 1, "", "data-source-unproven"
		}},
		{"claim of a job with a renewal", func(r *codec.ClaimRow) { r.RenewedAtMs = 1 }},
		{"accepted claim with a blocker", func(r *codec.ClaimRow) { r.BlockerID, r.OverlapAddress = "clm-0", "a" }},
		{"refused claim with no blocker", func(r *codec.ClaimRow) { r.State = "refused" }},
		{"refused claim with no address", func(r *codec.ClaimRow) { r.State, r.BlockerID = "refused", "clm-0" }},
		{"refused claim with a lease", func(r *codec.ClaimRow) {
			r.State, r.BlockerID, r.OverlapAddress, r.LeaseEndsAtMs = "refused", "clm-0", "a", 1
		}},
		{"refused claim with no job", func(r *codec.ClaimRow) {
			r.State, r.BlockerID, r.OverlapAddress, r.JobID, r.LeaseEndsAtMs = "refused", "clm-0", "a", "", 1
		}},
	} {
		row := good
		c.mutate(&row)

		if _, err = codec.ClaimFromRow(row); !errors.Is(err, codec.ErrClaimRow) {
			t.Errorf("%s: ClaimFromRow = %v, want ErrClaimRow", c.name, err)
		}
	}
}

// TestClaimFromRowReadsWholeRow proves that the claim of a whole workspace with no
// state reads with its mark and without a base.
func TestClaimFromRowReadsWholeRow(t *testing.T) {
	t.Parallel()

	got, err := codec.ClaimFromRow(codec.ClaimRow{
		ID: "clm-1", WorkspaceID: "ws-1", Base: "", Addresses: "[]", Principal: "@server", JobID: "job-1",
		TriggerName: "", State: "accepted", StartedAtMs: 1_700_000_000_000, EndedAtMs: 0,
		LeaseEndsAtMs: 0, RenewedAtMs: 0, BlockerID: "", OverlapAddress: "",
		StrictCase: "whole-workspace", RefusalCase: "", PlanID: "pln-1", NoState: true,
	})
	if err != nil || !got.NoState || got.Base != "" || got.StrictCase != workspace.StrictWholeWorkspace {
		t.Fatalf("whole claim with no state = %+v, %v, want its mark", got, err)
	}
}

// TestClaimFromRowReadsRefusedRow proves that a refused row reads as a refused
// claim with its blocker and address.
func TestClaimFromRowReadsRefusedRow(t *testing.T) {
	t.Parallel()

	row := codec.ClaimRow{
		ID: "clm-1", WorkspaceID: "ws-1", Base: "sv-1", Addresses: `["a","b"]`, Principal: "ada", JobID: "job-1",
		TriggerName: "", State: "refused", StartedAtMs: 1_700_000_000_000, EndedAtMs: 0,
		LeaseEndsAtMs: 0, RenewedAtMs: 0, BlockerID: "clm-0", OverlapAddress: "b",
		StrictCase: "", RefusalCase: "", PlanID: "pln-1", NoState: false,
	}

	refused, err := codec.ClaimFromRow(row)
	if err != nil || refused.State != workspace.ClaimRefused || refused.BlockerID != "clm-0" ||
		refused.OverlapAddress != "b" {
		t.Fatalf("refused row = %+v, %v, want a refused claim with its blocker", refused, err)
	}
}

// oversizeSet returns the stored text of a set one address over the bound.
func oversizeSet() string {
	parts := make([]string, workspace.MaxClaimAddresses+1)
	for i := range parts {
		parts[i] = `"` + strconv.Itoa(1_000_000+i) + `"`
	}

	return "[" + strings.Join(parts, ",") + "]"
}
