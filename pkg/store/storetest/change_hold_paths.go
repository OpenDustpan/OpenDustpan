package storetest

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// ChangeHoldWorld is one fresh SQL store, seen through the ports whose writes a
// change hold stops.
type ChangeHoldWorld struct {
	Workspaces WorkspaceStore
	Updates    UpdatesStore
	Claims     workspace.ClaimStore
	// Exec runs one SQL statement with no arguments, with no check of a port.
	// The statements are the same on every dialect.
	Exec func(t *testing.T, statement string)
	// EmptyBytes is the SQL literal of an empty byte string.
	EmptyBytes string
	// CountHolds returns the number of stored holds, the ended ones included.
	CountHolds func(t *testing.T) int
}

// ChangeHoldFactory returns a fresh ChangeHoldWorld for one subtest.
type ChangeHoldFactory func(t *testing.T) ChangeHoldWorld

// holdPath is one write path of a unit.
type holdPath struct {
	name string
	// prepare makes the unit and returns its ID and the write.
	prepare func(t *testing.T, w ChangeHoldWorld) (unitID string, write func() error)
	// goesOn is true for a call that a hold never stops.
	goesOn bool
}

// RunChangeHoldPaths tests each write path of a workspace and of a stack with an
// open hold, with a hold of a job that is gone, with a released hold and with a
// damaged hold.
func RunChangeHoldPaths(t *testing.T, newWorld ChangeHoldFactory) {
	t.Helper()
	testWorkspaceHoldRelease(t, newWorld)
	testReleaseWithoutState(t, newWorld)
	t.Run("authorized sealed workspace release", func(t *testing.T) {
		t.Parallel()
		testAuthorizedWorkspaceRelease(t, newWorld(t), changehold.OpenLeaseEnded)
	})
	t.Run("authorized sealed workspace recovery with opaque opening", func(t *testing.T) {
		t.Parallel()
		testAuthorizedWorkspaceRelease(t, newWorld(t), changehold.PreviewUnknown)
	})
	testEncryptedRelease(t, newWorld)
	t.Run("commit an unlocked hold release", func(t *testing.T) {
		t.Parallel()
		checkHoldCommit(t, newWorld(t), unlockedHoldState)
	})
	t.Run("commit a locked hold release", func(t *testing.T) {
		t.Parallel()
		checkHoldCommit(t, newWorld(t), lockedWithState)
	})
	t.Run("publish a fence without a state lock", func(t *testing.T) {
		t.Parallel()
		testUnlockedFence(t, newWorld(t))
	})

	testAuthorizedDeleted(t, newWorld)
	testDeletedStackHolds(t, newWorld)
	t.Run("a purge removes the holds of the unit", func(t *testing.T) {
		t.Parallel()

		testPurgeRemovesHolds(t, newWorld(t))
	})

	t.Run("unit openings", func(t *testing.T) {
		t.Parallel()

		testUnitOpenings(t, newWorld(t))
	})

	testHoldOfJobs(t, newWorld)
	testHoldReleaseClaims(t, newWorld)
	testReasonedUnlock(t, newWorld)
	testPulumiCancelHolds(t, newWorld)

	t.Run("a staged fence on a held workspace without a lock", func(t *testing.T) {
		t.Parallel()

		testHeldFenceWithoutLock(t, newWorld(t))
	})

	t.Run("force-unlock refused after a fence upload", func(t *testing.T) {
		t.Parallel()

		testHeldFenceCleanup(t, newWorld(t))
	})

	t.Run("force-unlock repeat after a hold opens", func(t *testing.T) {
		t.Parallel()

		testHeldRepeat(t, newWorld(t))
	})

	paths := append(workspaceHoldPaths(), stackHoldPaths()...)
	for _, p := range append(paths, forceUnlockPaths()...) {
		for _, h := range holdStates() {
			t.Run(p.name+"/"+h.name, func(t *testing.T) {
				t.Parallel()

				w := newWorld(t)
				unitID, write := p.prepare(t, w)
				w.Exec(t, fmt.Sprintf(h.row, unitID, lostJob))

				want := h.want
				if p.goesOn {
					want = nil
				}

				if err := write(); !errors.Is(err, want) {
					t.Fatalf("write = %v, want %v", err, want)
				}
			})
		}
	}
}

// holdState is one stored hold and the error of a write that it stops.
type holdState struct {
	want error
	name string
	row  string
}

func holdStates() []holdState {
	return []holdState{
		{changehold.ErrHeld, "open", holdRow("1", "'lease-ended'", "NULL", "'', '', ''")},
		{changehold.ErrHeld, "job is gone", holdRow("NULL", "''", "NULL", "'', '', ''")},
		{nil, "released", holdRow("1", "'lease-ended'", "2", "'released', 'user:omar', 'checked'")},
		{changehold.ErrInvalid, "damaged", holdRow("1", "'no-such-code'", "NULL", "'', '', ''")},
	}
}

// OpenHoldStatement returns the statement that stores an open hold of another job
// on the unit unitID. The ID comes from a test and never from a request.
func OpenHoldStatement(unitID string) string {
	return openHoldOfJob(unitID, lostJob)
}

// lostJob is the job of the holds of the suite.
const lostJob = "job-lost"

// openHoldOfJob returns the statement that stores an open hold of the
// first phase of the job jobID on the unit unitID.
func openHoldOfJob(unitID, jobID string) string {
	return fmt.Sprintf(holdRow("1", "'lease-ended'", "NULL", "'', '', ''"), unitID, jobID)
}

// testPurgeRemovesHolds proves that a purge removes the holds of its own unit
// and keeps those of another unit.
func testPurgeRemovesHolds(t *testing.T, w ChangeHoldWorld) {
	t.Helper()

	f := newFixture(t, w.Updates)
	kept := mustStackID(t, f.s, f.other(t)).String()
	gone := deleteFixtureStack(t, f)
	entry := lifecycleEntry(f.ref.Namespace, "unit:purge")

	w.Exec(t, OpenHoldStatement(gone.ID.String()))
	w.Exec(t, OpenHoldStatement(kept))

	if err := f.s.PurgeStack(t.Context(), gone.ID, f.fence, time.Time{}, entry); err != nil {
		t.Fatalf("purge the stack: %v", err)
	}

	if n := w.CountHolds(t); n != 1 {
		t.Fatalf("holds after the purge = %d, want only the one of the other stack", n)
	}
}

// holdRow returns the statement that stores a hold, with one verb for the unit
// and one for the job.
func holdRow(openedAt, openCode, endedAt, end string) string {
	return "INSERT INTO change_holds (unit_id, cause, job_id, phase, namespace_id, tool, operation_id, claim_token, " +
		"started_at_ms, opened_at_ms, open_code, ended_at_ms, end_kind, ended_by, end_reason) VALUES " +
		"('%s', 'end-not-confirmed', '%s', 0, 'ns-1', 'tool', 'op-lost', 1, 1, " +
		openedAt + ", " + openCode + ", " + endedAt + ", " + end + ")"
}

// workspaceHoldPaths returns the write paths of a workspace.
func workspaceHoldPaths() []holdPath {
	return []holdPath{
		{name: "workspace lock", goesOn: false, prepare: func(t *testing.T, w ChangeHoldWorld) (string, func() error) {
			t.Helper()

			ns, ws := holdWorkspace(t, w)

			return ws.ID.String(), func() error { return saveWithLock(t, w, ns, ws, "lock-new") }
		}},
		{name: "workspace save under its lock", goesOn: true, prepare: func(
			t *testing.T, w ChangeHoldWorld,
		) (string, func() error) {
			t.Helper()

			ns, ws := holdWorkspace(t, w)
			locked := lockTestWorkspace(t, w.Workspaces, ns, ws, "alice")

			return ws.ID.String(), func() error { return saveWithLock(t, w, ns, locked, locked.Lock.ID) }
		}},
		{name: "workspace unlocked declare", goesOn: false, prepare: func(
			t *testing.T, w ChangeHoldWorld,
		) (string, func() error) {
			t.Helper()

			ns, sv := holdUnlockedVersion(t, w)

			return sv.Workspace.String(), func() error {
				return w.Workspaces.CreateStateVersion(t.Context(), sv, ns.Fence(), generousPendingCap)
			}
		}},
		{name: "workspace unlocked finalize", goesOn: false, prepare: func(
			t *testing.T, w ChangeHoldWorld,
		) (string, func() error) {
			t.Helper()

			ns, sv := holdUnlockedVersion(t, w)
			pending := createPendingVersion(t, w.Workspaces, ns, sv)

			return sv.Workspace.String(), func() error {
				return finalizeRecorded(t, w.Workspaces, ns.Fence(), finalizedVersion(pending, now(), "v1"))
			}
		}},
		{name: "workspace apply claim", goesOn: false, prepare: prepareHoldClaim},
		workspaceHoldDelete("workspace delete", workspace.DeleteSafe),
		workspaceHoldDelete("workspace force delete", workspace.DeleteForced),
		{name: "workspace purge", goesOn: true, prepare: func(t *testing.T, w ChangeHoldWorld) (string, func() error) {
			t.Helper()

			ns := newWorkspaceNamespace(t, w.Workspaces, "acme")
			gone := deleteTestWorkspace(t, w.Workspaces, ns)
			entry := lifecycleEntry(ns.Name, "unit:purge")

			return gone.ID.String(), func() error {
				return w.Workspaces.PurgeWorkspace(t.Context(), gone.ID, ns.Fence(), time.Time{}, entry)
			}
		}},
		{
			name:   "workspace undelete",
			goesOn: false,
			prepare: func(t *testing.T, w ChangeHoldWorld) (string, func() error) {
				t.Helper()

				ns := newWorkspaceNamespace(t, w.Workspaces, "acme")
				gone := deleteTestWorkspace(t, w.Workspaces, ns)

				return gone.ID.String(), func() error {
					_, err := w.Workspaces.RestoreWorkspace(
						t.Context(), gone.ID, "", ns.Fence(), lifecycleEntry(ns.Name, "unit:restore"),
					)

					return err
				}
			},
		},
	}
}

// workspaceHoldDelete exercises a valid delete in each mode. A forced
// delete has the override for resources, but cannot override a change hold.
func workspaceHoldDelete(name string, mode workspace.DeleteMode) holdPath {
	return holdPath{name: name, goesOn: false, prepare: func(t *testing.T, w ChangeHoldWorld) (string, func() error) {
		t.Helper()

		ns, ws := holdWorkspace(t, w)
		entry := workspaceDeleteEntry(ns.Name)
		count := workspace.ResourcesNone
		if mode == workspace.DeleteForced {
			count = workspace.ResourcesSome
			entry.Action = "unit:delete-forced"
		}

		checked, err := workspace.NewCheckedState(ws.ID, "", count)
		if err != nil {
			t.Fatal(err)
		}

		guard := workspace.DeleteGuard{State: checked, Mode: mode}
		return ws.ID.String(), func() error {
			return w.Workspaces.DeleteWorkspace(t.Context(), ws.Ref, guard, ns.Fence(), inventory.Deletion{
				Entry: entry, PurgeAfter: purgeAt(),
			})
		}
	}}
}

// stackHoldPaths returns the write paths of a stack.
func stackHoldPaths() []holdPath {
	start := func(template stack.Plan) func(*testing.T, fixture) func() error {
		return func(t *testing.T, f fixture) func() error {
			t.Helper()

			// Parallel cases restore from their own fixture.
			plan := template
			if plan.Kind == stack.KindRestore {
				prior := f.end(t, f.run(t, f.ref, "prior", mutating()), stack.StatusSucceeded)
				plan.RestoredFrom = prior.Version
			}

			u := started(t, f.create(t, f.ref, "u1", plan))

			return func() error {
				_, err := f.s.StartUpdate(t.Context(), u, f.fence)

				return err
			}
		}
	}

	return []holdPath{
		stackHoldPath("stack update", false, start(mutating())),
		stackHoldPath("stack import", false, start(stack.Plan{
			Kind: stack.KindImport, DryRun: false, CreatedBy: "", RestoredFrom: 0, GitHead: "", GateBasis: "",
		})),
		stackHoldPath("stack restore", false, start(stack.Plan{
			Kind: stack.KindRestore, DryRun: false, CreatedBy: "", RestoredFrom: 0, GitHead: "", GateBasis: "",
		})),
		stackHoldPath("stack purge", true, func(t *testing.T, f fixture) func() error {
			t.Helper()

			gone := deleteFixtureStack(t, f)
			entry := lifecycleEntry(f.ref.Namespace, "unit:purge")

			return func() error {
				return f.s.PurgeStack(t.Context(), gone.ID, f.fence, time.Time{}, entry)
			}
		}),
		stackHoldPath("stack preview", true, start(preview())),
		stackHoldPath("stack rename", false, func(t *testing.T, f fixture) func() error {
			t.Helper()

			return func() error {
				return f.s.RenameStack(t.Context(), f.ref, "renamed", f.fence, renameEntry(f.ref.Namespace, f.ref))
			}
		}),
		stackHoldPath("stack delete", false, func(t *testing.T, f fixture) func() error {
			t.Helper()

			return func() error {
				return f.s.DeleteStack(t.Context(), f.ref, f.fence, stack.EmptyGuard(), inventory.Deletion{
					Entry: deleteEntry(f.ref.Namespace), PurgeAfter: purgeAt(),
				})
			}
		}),
		stackHoldPath("stack force delete", false, func(t *testing.T, f fixture) func() error {
			t.Helper()

			return func() error {
				return f.s.ForceDeleteStack(t.Context(), f.ref, f.fence, inventory.Deletion{
					Entry: deleteEntry(f.ref.Namespace), PurgeAfter: purgeAt(),
				})
			}
		}),
		stackHoldPath("stack undelete", false, func(t *testing.T, f fixture) func() error {
			t.Helper()

			gone := deleteFixtureStack(t, f)

			return func() error {
				_, err := f.s.RestoreStack(
					t.Context(), gone.ID, "", f.fence, lifecycleEntry(f.ref.Namespace, "unit:restore"),
				)

				return err
			}
		}),
	}
}

// stackHoldPath returns the path called name whose write prepare returns.
func stackHoldPath(name string, goesOn bool, prepare func(*testing.T, fixture) func() error) holdPath {
	return holdPath{name: name, goesOn: goesOn, prepare: func(t *testing.T, w ChangeHoldWorld) (string, func() error) {
		t.Helper()

		f := newFixture(t, w.Updates)
		id := mustStackID(t, f.s, f.ref).String()

		return id, prepare(t, f)
	}}
}

// holdWorkspace makes a workspace with no lock.
func holdWorkspace(t *testing.T, w ChangeHoldWorld) (namespace.Namespace, workspace.Workspace) {
	t.Helper()

	ns := newWorkspaceNamespace(t, w.Workspaces, "acme")

	return ns, createTestWorkspace(t, w.Workspaces, ns, "network")
}

// holdUnlockedVersion makes a workspace that allows an unlocked write, and
// returns the version of such a write.
func holdUnlockedVersion(t *testing.T, w ChangeHoldWorld) (namespace.Namespace, workspace.StateVersion) {
	t.Helper()

	ns, ws := holdWorkspace(t, w)
	ws = turnOnUnlockedSwitches(t, w.Workspaces, ns, ws)

	sv := newPendingVersion(t, ws, "", stateInput("l1", "v1", 1))
	sv.Holder = "ci"
	sv.UnlockedWrite = true

	return ns, sv
}

// saveWithLock saves ws with the lock ID lockID.
func saveWithLock(
	t *testing.T, w ChangeHoldWorld, ns namespace.Namespace, ws workspace.Workspace, lockID string,
) error {
	t.Helper()

	ws.Lock = workspace.Lock{
		LockedAt: now(), ID: lockID, Holder: "bob", Reason: "apply", TokenID: "tok-bob", JobID: "",
	}
	ws.UpdatedAt = now().Add(time.Hour)
	ws.Revision++

	return w.Workspaces.SaveWorkspace(t.Context(), ws, ns.Fence())
}

// prepareHoldClaim registers an apply claim of the local wrapper.
func prepareHoldClaim(t *testing.T, w ChangeHoldWorld) (string, func() error) {
	t.Helper()

	ns, ws := holdWorkspace(t, w)
	claim := workspace.Claim{
		NoState: false, StrictCase: "", RefusalCase: "", PlanID: "", LastClientSerial: nil,
		ID: "clm-new", WorkspaceID: ws.ID, Base: "sv-base", Addresses: []string{"null_resource.a"}, Principal: "al",
		JobID: "", Trigger: "", State: workspace.ClaimAccepted, BlockerID: "", OverlapAddress: "",
		StartedAt: now(), EndedAt: time.Time{}, LeaseEndsAt: now().Add(time.Hour), RenewedAt: time.Time{},
	}

	return ws.ID.String(), func() error {
		return w.Claims.WithClaims(t.Context(), ws.ID, ns.Fence(), func(tx workspace.ClaimTx) error {
			return tx.Insert(t.Context(), claim, workspacetest.AcceptEntry(ns.Fence()))
		})
	}
}
