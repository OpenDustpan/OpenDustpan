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

	attempt := identity.NewJobAttempt("op-1", 1)
	none := identity.StoredJobAttempt("")

	version := func(id StateVersionID, ws ID, job string, by identity.JobAttempt) *StateVersion {
		var sv StateVersion

		sv.ID, sv.Workspace = id, ws
		sv.Origin = identity.StateOrigin{Job: job, Commit: ""}
		sv = sv.WithAttempt(by)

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
		"the base":                          {based(), version("sv-base", "ws-1", "", none), attempt, true},
		"a version of the attempt":          {based(), version("sv-2", "ws-1", "job-1", attempt), attempt, true},
		"no state with the mark":            {empty(), nil, attempt, true},
		"first version of the attempt":      {empty(), version("sv-1", "ws-1", "job-1", attempt), attempt, true},
		"no state with a base":              {based(), nil, attempt, false},
		"no state with a mark and a base":   {damaged(), nil, attempt, false},
		"the base next to the mark":         {damaged(), version("sv-base", "ws-1", "", none), attempt, false},
		"a first version of another writer": {empty(), version("sv-1", "ws-1", "", none), attempt, false},
		"a version with no ID":              {empty(), version("", "ws-1", "", none), attempt, false},
		"the base of another workspace":     {based(), version("sv-base", "ws-2", "", none), attempt, false},
		"the attempt in another workspace":  {based(), version("sv-2", "ws-2", "job-1", attempt), attempt, false},
		"a version of another job":          {based(), version("sv-2", "ws-1", "job-2", attempt), attempt, false},
		"a version of another attempt":      {based(), version("sv-2", "ws-1", "job-1", identity.NewJobAttempt("op-1", 2)), attempt, false},
		"a version of an unknown attempt":   {based(), version("sv-2", "ws-1", "job-1", none), none, false},
		"a version with no job, and no job": {noJob(), version("sv-2", "ws-1", "", none), none, false},
		"a write of an unknown attempt":     {based(), version("sv-2", "ws-1", "job-1", attempt), none, false},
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

// TestCheckWholeReadHostile gives the check of the version that the job reads each
// version that a store with a defect could return.
func TestCheckWholeReadHostile(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		mod func(c *Claim, sv *StateVersion)
		ok  bool
	}{
		"the base":                  {func(*Claim, *StateVersion) {}, true},
		"a version of the job":      {func(_ *Claim, sv *StateVersion) { sv.ID, sv.Origin.Job = "sv-2", "job-1" }, true},
		"another workspace":         {func(_ *Claim, sv *StateVersion) { sv.Workspace = "ws-2" }, false},
		"a version not complete":    {func(_ *Claim, sv *StateVersion) { sv.Status = StatusPending }, false},
		"another writer":            {func(_ *Claim, sv *StateVersion) { sv.ID = "sv-2" }, false},
		"another job":               {func(_ *Claim, sv *StateVersion) { sv.ID, sv.Origin.Job = "sv-2", "job-2" }, false},
		"the base next to the mark": {func(c *Claim, _ *StateVersion) { c.NoState = true }, false},
	} {
		var (
			c  Claim
			sv StateVersion
		)

		c.ID, c.WorkspaceID, c.JobID, c.Base = "clm-1", "ws-1", "job-1", "sv-base"
		sv.ID, sv.Workspace, sv.Status = "sv-base", "ws-1", StatusFinalized
		tc.mod(&c, &sv)

		if err := checkWholeRead(&c, &sv); tc.ok != (err == nil) || (!tc.ok && !errors.Is(err, ErrBaseSuperseded)) {
			t.Errorf("%s: checkWholeRead = %v, want ok %v or ErrBaseSuperseded", name, err, tc.ok)
		}
	}

	var based, empty Claim

	based.Base, empty.NoState = "sv-base", true

	if err := checkWholeRead(&based, nil); !errors.Is(err, ErrBaseSuperseded) || errors.Is(err, ErrNoState) {
		t.Errorf("no state with a base: checkWholeRead = %v, want ErrBaseSuperseded", err)
	}

	if err := checkWholeRead(&empty, nil); !errors.Is(err, ErrNoState) {
		t.Errorf("no state with the mark: checkWholeRead = %v, want ErrNoState", err)
	}
}

// TestWholeBodyLineage checks this layer without the declaration or the store.
func TestWholeBodyLineage(t *testing.T) {
	t.Parallel()
	var sv, cur StateVersion
	var body uploadedBody
	sv.Serial, sv.Lineage = 43, "other"
	body.serial, body.lineage = 43, "other"
	cur.Lineage = "original"
	if err := checkWholeBody(&sv, &body, &cur); !errors.Is(err, ErrLineageMismatch) {
		t.Fatalf("lineage = %v, want ErrLineageMismatch", err)
	}
}
