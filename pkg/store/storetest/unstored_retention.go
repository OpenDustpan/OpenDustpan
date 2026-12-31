//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package storetest

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// UnstoredRetentionWorld is one fresh store for the recovery file retention
// suite, with the tests that seed and read the item key row.
type UnstoredRetentionWorld struct {
	ChangeHoldWorld

	Retention job.UnstoredRetention
	// SeedItemKey stores the item key row of the recovery file id of the
	// workspace wsID, with the item ID item.
	SeedItemKey func(t *testing.T, wsID, id, item string)
	// Shredded reports whether the item key row id is shredded.
	Shredded func(t *testing.T, id string) bool
	// Reconciled reports the reconciled_at_ms of the receipt of jobID, and
	// whether the receipt exists.
	Reconciled func(t *testing.T, jobID, attempt, invocation string) (bool, int64)
	// ReceiptExists reports whether the receipt of jobID, attempt and invocation exists.
	ReceiptExists func(t *testing.T, jobID, attempt, invocation string) bool
}

// RunUnstoredRetention tests the retention of recovery files: only an expired,
// reconciled file of a job without an open hold is deleted, with its item key
// shredded, and a release marks the files of its jobs reconciled and records
// their disposition in the audit entry.
//
//nolint:cyclop,gocognit,maintidx // The suite keeps every disposition and refusal in one function.
func RunUnstoredRetention(t *testing.T, newWorld func(*testing.T) UnstoredRetentionWorld) {
	t.Helper()

	t.Run("unreconciled, unexpired and held files stay", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		_, _, ws, _ := heldWorkspaceWithState(t, w.ChangeHoldWorld)
		const body = `{"version":4,"lineage":"l1","serial":2}`
		seedUnstoredReceipt(t, w.ChangeHoldWorld, ws.ID.String(), body, "timely", "kept", "")
		w.SeedItemKey(t, ws.ID.String(), "ik-test", "ust-x")

		now := time.Now().UTC()
		got, err := w.Retention.ListExpiredUnstoredStates(t.Context(), now, 10)
		if err != nil || len(got) != 0 {
			t.Fatalf("ListExpiredUnstoredStates = %v, %v; want none", got, err)
		}

		// Expired, but not reconciled: still no deletion.
		w.Exec(t, "UPDATE job_unstored_states SET expires_at_ms = 1, reconciled_at_ms = NULL "+
			"WHERE job_id = '"+lostJob+"'")
		if got, err = w.Retention.ListExpiredUnstoredStates(t.Context(), now, 10); err != nil || len(got) != 0 {
			t.Fatalf("unreconciled = %v, %v; want none", got, err)
		}

		// Reconciled and expired while the hold is open: also no deletion.
		w.Exec(t, "UPDATE job_unstored_states SET reconciled_at_ms = 1 WHERE job_id = '"+lostJob+"'")
		if got, err = w.Retention.ListExpiredUnstoredStates(t.Context(), now, 10); err != nil || len(got) != 0 {
			t.Fatalf("held = %v, %v; want none", got, err)
		}
		seed := receiptForJob(t, w.ChangeHoldWorld, body)
		fence := fenceForWorkspace(t, w, "acme")
		_, err = w.Retention.PurgeExpiredUnstoredState(t.Context(), fence, job.UnstoredExpired{
			Namespace: "acme", Fence: fence, Receipt: job.UnstoredReceipt{
				Job: lostJob, Attempt: seed.attempt, Invocation: seed.invocation, Result: "kept", SHA256: seed.sha,
				BlobKey: "job/" + lostJob + "/unstored-state/" + seed.attempt + "/" + seed.invocation + "/ustw-x",
				ItemKey: "ik-test",
			},
		})
		if !errors.Is(err, job.ErrUnstoredNotReady) {
			t.Fatalf("purge under hold = %v, want ErrUnstoredNotReady", err)
		}
		if w.Shredded(t, "ik-test") {
			t.Fatal("the item key of a held recovery file is shredded")
		}
	})

	t.Run("reconciled expired file purges and shreds its key", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		_, _, ws, _ := heldWorkspaceWithState(t, w.ChangeHoldWorld)
		const body = `{"version":4,"lineage":"l1","serial":2}`
		seedUnstoredReceipt(t, w.ChangeHoldWorld, ws.ID.String(), body, "timely", "kept", "")
		w.SeedItemKey(t, ws.ID.String(), "ik-test", "ust-x")
		w.Exec(t, "UPDATE job_unstored_states SET expires_at_ms = 1, reconciled_at_ms = 1 "+
			"WHERE job_id = '"+lostJob+"'")
		w.Exec(t, "UPDATE change_holds SET ended_at_ms = 1, end_kind = 'released', ended_by = 'alice', "+
			"end_reason = 'checked' WHERE job_id = '"+lostJob+"'")

		items, err := w.Retention.ListExpiredUnstoredStates(t.Context(), time.Now().UTC(), 10)
		if err != nil || len(items) != 1 || items[0].Receipt.Job != lostJob || items[0].Fence.Namespace != "acme" {
			t.Fatalf("ListExpiredUnstoredStates = %+v, %v; want one item", items, err)
		}
		rec, err := w.Retention.PurgeExpiredUnstoredState(t.Context(), items[0].Fence, items[0])
		if err != nil || rec.Job != lostJob {
			t.Fatalf("PurgeExpiredUnstoredState = %+v, %v", rec, err)
		}
		if !w.Shredded(t, "ik-test") {
			t.Fatal("the item key of the purged recovery file is not shredded")
		}
		if w.ReceiptExists(t, lostJob, rec.Attempt, rec.Invocation) {
			t.Fatal("the receipt exists after purge")
		}
		if _, err = w.Retention.PurgeExpiredUnstoredState(t.Context(), items[0].Fence, items[0]); !errors.Is(err,
			job.ErrUnstoredNotReady) {
			t.Fatalf("second purge = %v, want ErrUnstoredNotReady", err)
		}
	})

	t.Run("lost receipt purges without an item key", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		_, _, ws, _ := heldWorkspaceWithState(t, w.ChangeHoldWorld)
		seedUnstoredReceipt(t, w.ChangeHoldWorld, ws.ID.String(), "", "timely", "lost", "")
		w.Exec(t, "UPDATE job_unstored_states SET expires_at_ms = 1, reconciled_at_ms = 1 "+
			"WHERE job_id = '"+lostJob+"'")
		w.Exec(t, "UPDATE change_holds SET ended_at_ms = 1, end_kind = 'released', ended_by = 'alice', "+
			"end_reason = 'checked' WHERE job_id = '"+lostJob+"'")

		items, err := w.Retention.ListExpiredUnstoredStates(t.Context(), time.Now().UTC(), 10)
		if err != nil || len(items) != 1 || items[0].Receipt.Result != "lost" {
			t.Fatalf("ListExpiredUnstoredStates = %+v, %v; want one lost item", items, err)
		}
		if _, err = w.Retention.PurgeExpiredUnstoredState(t.Context(), items[0].Fence, items[0]); err != nil {
			t.Fatalf("PurgeExpiredUnstoredState = %v", err)
		}
	})

	t.Run("release marks the file reconciled and audits its disposition", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		ns, ws := holdWorkspace(t, w.ChangeHoldWorld)
		w.Exec(t, openHoldOfJob(ws.ID.String(), lostJob))
		w.Exec(t, "UPDATE change_holds SET tool = 'opentofu', namespace_id = "+
			"(SELECT id FROM namespaces WHERE name = 'acme')")
		const body = `{"version":4,"lineage":"l1","serial":2}`
		seed := seedUnstoredReceipt(t, w.ChangeHoldWorld, ws.ID.String(), body, "timely", "kept", "sv-recovered")
		w.SeedItemKey(t, ws.ID.String(), "ik-test", "ust-x")

		s, ok := w.Workspaces.(authorizedWorkspaceStore)
		if !ok {
			t.Fatalf("no authorized release store on %T", w.Workspaces)
		}
		cfg := workspaceConfigOver(t, s)
		var in changehold.Release
		in.Unit = releaseTarget(t, ws.Ref, ws.ID, workspace.InventoryTool)
		in.Fence = ns.Fence()
		in.Principal.Kind, in.Principal.Subject, in.Principal.Admin = identity.KindPerson, "admin", true
		in.By.Channel = audit.ChannelAPI
		in.Request = changehold.ReleaseRequest{Jobs: []string{lostJob}, Reason: releaseReason}
		service := changeholdsvc.NewReleaseService(
			changeholdsvc.ReleaseGuard{Authorizer: identity.AdminOnly{}, Audit: s}, &cfg, s,
		)
		if err := service.Release(t.Context(), &in); err != nil {
			t.Fatalf("release: %v", err)
		}

		exists, reconciled := w.Reconciled(t, lostJob, seed.attempt, seed.invocation)
		if !exists || reconciled == 0 {
			t.Fatalf("receipt after release exists = %t, reconciled = %d; want reconciled", exists, reconciled)
		}
		listing, err := s.List(t.Context(), ns.Name, audit.Page{Size: audit.MaxPageSize, Before: 0})
		if err != nil {
			t.Fatalf("list audit: %v", err)
		}
		var found bool
		for i := range listing.Entries {
			e := &listing.Entries[i]
			if e.Action != string(identity.ActionUnitWriteForced) {
				continue
			}
			for _, ch := range e.Changes {
				if ch.Key != "recoveryFiles" {
					continue
				}
				found = true
				var files []changehold.RecoveryFile
				if json.Unmarshal([]byte(ch.New), &files) != nil || len(files) != 1 ||
					files[0].Job != lostJob || files[0].Disposition != "stored" ||
					files[0].StoredVersion != "sv-recovered" || files[0].SHA256 != seed.sha {
					t.Fatalf("recoveryFiles change = %q", ch.New)
				}
			}
		}
		if !found {
			t.Fatal("release audit entry has no recoveryFiles change")
		}
		_ = slices.Clone(in.Request.Jobs)
	})

	t.Run("release audit records no-file, kept and lost dispositions", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			result      string
			reason      string
			stored      string
			wantResult  string
			wantReason  string
			wantDispose string
		}{
			{
				name: "no file", result: "", reason: "", stored: "", wantResult: "none", wantReason: "",
				wantDispose: "no-file",
			},
			{
				name: "kept file", result: "kept", reason: "", stored: "", wantResult: "kept", wantReason: "",
				wantDispose: "kept",
			},
			{
				name: "lost file", result: "lost", reason: "not-accepted", stored: "", wantResult: "lost",
				wantReason: "not-accepted", wantDispose: "lost",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				w := newWorld(t)
				ns, ws := holdWorkspace(t, w.ChangeHoldWorld)
				w.Exec(t, openHoldOfJob(ws.ID.String(), lostJob))
				w.Exec(t, "UPDATE change_holds SET tool = 'opentofu', namespace_id = "+
					"(SELECT id FROM namespaces WHERE name = 'acme')")
				if tc.result != "" {
					body := `{"version":4,"lineage":"l1","serial":2}`
					if tc.result == "lost" {
						body = ""
					}
					seedUnstoredReceipt(t, w.ChangeHoldWorld, ws.ID.String(), body, "timely", tc.result, tc.stored)
				}
				s, ok := w.Workspaces.(authorizedWorkspaceStore)
				if !ok {
					t.Fatalf("no authorized release store on %T", w.Workspaces)
				}
				cfg := workspaceConfigOver(t, s)
				var in changehold.Release
				in.Unit = releaseTarget(t, ws.Ref, ws.ID, workspace.InventoryTool)
				in.Fence = ns.Fence()
				in.Principal.Kind, in.Principal.Subject, in.Principal.Admin = identity.KindPerson, "admin", true
				in.By.Channel = audit.ChannelAPI
				in.Request = changehold.ReleaseRequest{Jobs: []string{lostJob}, Reason: releaseReason}
				service := changeholdsvc.NewReleaseService(
					changeholdsvc.ReleaseGuard{Authorizer: identity.AdminOnly{}, Audit: s}, &cfg, s,
				)
				if err := service.Release(t.Context(), &in); err != nil {
					t.Fatalf("release: %v", err)
				}
				listing, err := s.List(t.Context(), ns.Name, audit.Page{Size: audit.MaxPageSize, Before: 0})
				if err != nil {
					t.Fatalf("list audit: %v", err)
				}
				var found bool
				for i := range listing.Entries {
					e := &listing.Entries[i]
					if e.Action != string(identity.ActionUnitWriteForced) {
						continue
					}
					for _, ch := range e.Changes {
						if ch.Key != "recoveryFiles" {
							continue
						}
						found = true
						var files []changehold.RecoveryFile
						if json.Unmarshal([]byte(ch.New), &files) != nil || len(files) != 1 ||
							files[0].Job != lostJob || files[0].Result != tc.wantResult ||
							files[0].Reason != tc.wantReason || files[0].Disposition != tc.wantDispose {
							t.Fatalf("recoveryFiles change = %q", ch.New)
						}
					}
				}
				if !found {
					t.Fatal("release audit entry has no recoveryFiles change")
				}
			})
		}
	})
}

// fenceForWorkspace reads the fence of the namespace name.
func fenceForWorkspace(t *testing.T, w UnstoredRetentionWorld, name namespace.Name) namespace.Fence {
	t.Helper()
	ns, err := w.Workspaces.GetNamespace(t.Context(), name)
	if err != nil {
		t.Fatalf("get namespace %s: %v", name, err)
	}

	return ns.Fence()
}
