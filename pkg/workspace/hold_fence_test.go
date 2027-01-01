package workspace_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type stagedHold struct {
	Before, After workspace.Workspace
	Candidate     workspace.StateVersion
	Expect        workspace.StateVersionID
}

type holdAdapter struct {
	workspace.StateStore

	deny       error
	missing    bool
	staged     *stagedHold
	committing *workspace.HoldRelease
}

func (a *holdAdapter) AuthorizeHoldRelease(_ context.Context, in *workspace.HoldRelease) (func(
	context.Context, workspace.Workspace, workspace.Workspace, workspace.StateVersion, workspace.StateVersionID,
) (bool, error), error,
) {
	if a.deny != nil || a.missing {
		return nil, a.deny
	}

	return func(_ context.Context, before, after workspace.Workspace, sv workspace.StateVersion,
		expect workspace.StateVersionID,
	) (bool, error) {
		a.committing = in
		a.staged = &stagedHold{Before: before, After: after, Candidate: sv, Expect: expect}

		return true, workspace.ErrConcurrentModification
	}, nil
}

func (s *fenceStage) holdInput(t *testing.T) *workspace.HoldRelease {
	t.Helper()
	unit, err := identity.UnitObject(workspace.InventoryTool, s.w.Ref.Namespace, s.w.Ref.Name.String())
	if err != nil {
		t.Fatal(err)
	}
	var in workspace.HoldRelease
	in.Unit, in.Fence = unit.WithUnitID(s.w.ID.String()), s.fence
	in.Principal.Kind, in.Principal.Subject = identity.KindPerson, "admin"
	in.Jobs, in.Reason = []string{"job-held"}, "checked the remote state"
	in.By.Subject, in.By.RequestID = "forged", "request"
	return &in
}

func (s *fenceStage) holdAdapter() *holdAdapter {
	a := &holdAdapter{StateStore: s.f.store, deny: nil, missing: false, staged: nil, committing: nil}
	s.f.sealed.SetStatesForTest(a)
	return a
}

func (s *fenceStage) lockForHold(t *testing.T, job string) {
	t.Helper()
	w, err := s.f.sealed.Lock(t.Context(), s.w.ID, "runner", "apply")
	if err != nil {
		t.Fatal(err)
	}
	s.f.store.mu.Lock()
	defer s.f.store.mu.Unlock()
	w.Lock.JobID = job
	s.f.store.workspaces[w.ID] = w
	s.w = w
}

func TestFenceHeldUnitStagesOnlyForAtomicCommit(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"unlocked", "held job lock"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := unlockedFenceStage(t, stateDoc)
			if name == "held job lock" {
				s.lockForHold(t, "job-held")
			}
			a := s.holdAdapter()
			in := s.holdInput(t)
			err := s.f.sealed.FenceHeldUnit(t.Context(), in)
			if !errors.Is(err, workspace.ErrConcurrentModification) || a.staged == nil || a.committing == nil {
				t.Fatalf("expected transaction refusal, got %v", err)
			}
			in.Jobs[0] = "job-other"
			in.Principal.Subject = "forged"
			got := a.committing
			if got.Principal.Subject != "admin" || got.Jobs[0] != "job-held" || got.Fence != s.fence ||
				got.By.Subject != "" ||
				got.By.RequestID != "request" {
				t.Fatal("transaction did not get the original request and transport facts")
			}
			s.checkHoldFence(t, a.staged)
			s.assertAfterCommit(t, &a.staged.Candidate, 0)
		})
	}
}

func (s *fenceStage) checkHoldFence(t *testing.T, staged *stagedHold) {
	t.Helper()
	assertStagedFence(t, &staged.Candidate)
	if staged.Before != s.w || staged.Expect != s.cur.ID || staged.Candidate.CreatedAt != staged.Candidate.FinalizedAt {
		t.Fatal("wrong transaction preconditions or time")
	}
	after := staged.After
	if !s.w.Lock.Locked() {
		if after != s.w {
			t.Fatal("unlocked workspace changed")
		}
		return
	}
	last := after.LastRelease
	if after.Lock.Locked() || after.Revision != s.w.Revision+1 || last.Kind != workspace.ReleaseForced ||
		last.LockID != s.w.Lock.ID || last.By != "admin" || last.At != staged.Candidate.FinalizedAt {
		t.Fatal("wrong forced release for held job")
	}
}

func TestFenceHeldUnitRequiresTrustedAdapter(t *testing.T) {
	t.Parallel()
	s := unlockedFenceStage(t, stateDoc)
	in := s.holdInput(t)
	ctx := t.Context()
	before := s.f.store.singleReads.Load()
	err := s.f.sealed.FenceHeldUnit(ctx, in)
	if !errors.Is(err, workspace.ErrMissingDependency) {
		t.Fatalf("ordinary state store: %v", err)
	}
	a := s.holdAdapter()
	a.missing = true
	err = s.f.sealed.FenceHeldUnit(ctx, in)
	if !errors.Is(err, workspace.ErrMissingDependency) {
		t.Fatalf("missing transaction: %v", err)
	}
	a.missing = false
	a.deny = identity.ErrDenied
	in.Principal.Admin = true
	err = s.f.sealed.FenceHeldUnit(ctx, in)
	if !errors.Is(err, identity.ErrDenied) || a.staged != nil || s.f.store.singleReads.Load() != before {
		t.Fatalf("untrusted admin reached workspace: %v", err)
	}
	s.unchanged(t, 0)
}

func TestFenceHeldUnitRefusesBeforeStaging(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		doc  string
		want error
	}{
		{"job context", stateDoc, identity.ErrDenied},
		{"other lock", stateDoc, workspace.ErrLockedByOther},
		{"stale fence", stateDoc, namespace.ErrFenced},
		{"renamed", stateDoc, workspace.ErrNotFound},
		{"client encrypted", envelope, workspace.ErrClientEncrypted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := unlockedFenceStage(t, tc.doc)
			a := s.holdAdapter()
			in := s.holdInput(t)
			ctx := t.Context()
			switch tc.name {
			case "job context":
				ctx = workspace.WithJob(ctx, "job-held")
			case "other lock":
				s.lockForHold(t, "job-other")
			case "stale fence":
				in.Fence.FailoverVersion++
			case "renamed":
				unit, err := identity.UnitObject(workspace.InventoryTool, s.w.Ref.Namespace, "old")
				if err != nil {
					t.Fatal(err)
				}
				in.Unit = unit.WithUnitID(s.w.ID.String())
			case "client encrypted":
				// The encrypted document alone must prevent publication.
			default:
				t.Fatal("unknown refusal")
			}
			if err := s.f.sealed.FenceHeldUnit(ctx, in); !errors.Is(err, tc.want) || a.staged != nil {
				t.Fatalf("got %v, want %v before transaction", err, tc.want)
			}
			s.unchanged(t, 0)
		})
	}
}

func TestFenceHeldUnitNoStateStillRequiresAtomicCommit(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"unlocked", "held job lock"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSealFixture(t)
			ctx := t.Context()
			ns, err := f.namespaces.WritableHere(ctx, f.ws.Ref.Namespace)
			if err != nil {
				t.Fatal(err)
			}
			w, err := f.sealed.GetByID(ctx, f.ws.ID)
			if err != nil {
				t.Fatal(err)
			}
			var empty workspace.StateVersion
			s := fenceStage{f: f, w: w, cur: empty, fence: ns.Fence()}
			if name == "held job lock" {
				s.lockForHold(t, "job-held")
			}
			a := s.holdAdapter()
			err = f.sealed.FenceHeldUnit(ctx, s.holdInput(t))
			if !errors.Is(err, workspace.ErrConcurrentModification) || a.staged == nil {
				t.Fatalf("expected no-state transaction refusal, got %v", err)
			}
			s.checkNoStateRefusal(t, a.staged)
		})
	}
}

func (s *fenceStage) checkNoStateRefusal(t *testing.T, staged *stagedHold) {
	t.Helper()
	if staged.Before != s.w || staged.After != s.w || staged.Expect != "" ||
		!reflect.ValueOf(staged.Candidate).IsZero() {
		t.Fatal("expected unchanged workspace, no prior version and no candidate")
	}
	after, err := s.f.sealed.GetByID(t.Context(), s.w.ID)
	if err != nil || after != s.w || pendingCount(s.f.store) != 0 {
		t.Fatalf("no-state refusal changed the workspace or staged a version: %v", err)
	}
}

func TestFenceHeldUnitStateReadFailureIsNotAnEmptyWorkspace(t *testing.T) {
	t.Parallel()
	s := unlockedFenceStage(t, stateDoc)
	a := s.holdAdapter()
	s.f.store.failCurrent = context.DeadlineExceeded
	err := s.f.sealed.FenceHeldUnit(t.Context(), s.holdInput(t))
	s.f.store.failCurrent = nil
	if !errors.Is(err, context.DeadlineExceeded) || a.staged != nil {
		t.Fatalf("state read failure reached release transaction: %v", err)
	}
	s.unchanged(t, 0)
}

func TestFenceHeldUnitEncryptedOverride(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		ns, unit bool
	}{
		{"namespace only", true, false},
		{"unit only", false, true},
		{"both", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := unlockedFenceStage(t, envelope)
			s.lockForHold(t, "job-held")
			s.f.store.mu.Lock()
			ns := s.f.store.namespaces[s.w.Ref.Namespace]
			ns.Overrides.Forced = tc.ns
			s.f.store.namespaces[ns.Name] = ns
			s.w.Overrides.Forced = tc.unit
			s.f.store.workspaces[s.w.ID] = s.w
			s.f.store.mu.Unlock()

			a := s.holdAdapter()
			err := s.f.sealed.FenceHeldUnit(t.Context(), s.holdInput(t))
			if tc.ns && tc.unit {
				var empty workspace.StateVersion
				if !errors.Is(err, workspace.ErrConcurrentModification) || a.staged == nil ||
					a.staged.Before != s.w || a.staged.After != s.w || a.staged.Expect != s.cur.ID ||
					!reflect.DeepEqual(a.staged.Candidate, empty) {
					t.Fatalf("expected a refused override bound to the encrypted parent, got %v", err)
				}
			} else if !errors.Is(err, workspace.ErrClientEncrypted) || a.staged != nil {
				t.Fatalf("one switch allowed a transaction, got %v", err)
			}
			s.unchanged(t, 0)
		})
	}
}
