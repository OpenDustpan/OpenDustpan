package workspace

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// TestCheckWholeCurrentHostile gives the check of the current version each version
// that a store with a defect could return.
func TestCheckWholeCurrentHostile(t *testing.T) {
	t.Parallel()

	const attempt = identity.JobAttempt("op-1/1")

	version := func(id StateVersionID, ws ID, job string, by identity.JobAttempt) *StateVersion {
		var sv StateVersion

		sv.ID, sv.Workspace = id, ws
		sv.Origin = identity.StateOrigin{Job: job, Commit: ""}.WithAttempt(by)

		return &sv
	}

	based := func() *Claim {
		var c Claim

		c.ID, c.WorkspaceID, c.JobID, c.Base = "clm-1", "ws-1", "job-1", "sv-base"

		return &c
	}

	empty := func() *Claim {
		c := based()
		c.Base, c.NoState = "", true

		return c
	}

	damaged := func() *Claim {
		c := based()
		c.NoState = true

		return c
	}

	noJob := func() *Claim {
		c := based()
		c.JobID = ""

		return c
	}

	for name, tc := range map[string]struct {
		claim *Claim
		cur   *StateVersion
		by    identity.JobAttempt
		ok    bool
	}{
		"the base":                          {based(), version("sv-base", "ws-1", "", ""), attempt, true},
		"a version of the attempt":          {based(), version("sv-2", "ws-1", "job-1", attempt), attempt, true},
		"no state with the mark":            {empty(), nil, attempt, true},
		"first version of the attempt":      {empty(), version("sv-1", "ws-1", "job-1", attempt), attempt, true},
		"no state with a base":              {based(), nil, attempt, false},
		"no state with a mark and a base":   {damaged(), nil, attempt, false},
		"the base next to the mark":         {damaged(), version("sv-base", "ws-1", "", ""), attempt, false},
		"a first version of another writer": {empty(), version("sv-1", "ws-1", "", ""), attempt, false},
		"a version with no ID":              {empty(), version("", "ws-1", "", ""), attempt, false},
		"the base of another workspace":     {based(), version("sv-base", "ws-2", "", ""), attempt, false},
		"the attempt in another workspace":  {based(), version("sv-2", "ws-2", "job-1", attempt), attempt, false},
		"a version of another job":          {based(), version("sv-2", "ws-1", "job-2", attempt), attempt, false},
		"a version of another attempt":      {based(), version("sv-2", "ws-1", "job-1", "op-1/2"), attempt, false},
		"a version of an unknown attempt":   {based(), version("sv-2", "ws-1", "job-1", ""), "", false},
		"a version with no job, and no job": {noJob(), version("sv-2", "ws-1", "", ""), "", false},
		"a write of an unknown attempt":     {based(), version("sv-2", "ws-1", "job-1", attempt), "", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := checkWholeCurrent(tc.claim, tc.cur, tc.by)
			if tc.ok != (err == nil) || (!tc.ok && !errors.Is(err, ErrBaseSuperseded)) {
				t.Fatalf("checkWholeCurrent = %v, want ok %v or ErrBaseSuperseded", err, tc.ok)
			}
		})
	}
}
