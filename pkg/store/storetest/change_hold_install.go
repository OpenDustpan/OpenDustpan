package storetest

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// RunUnstoredInstall tests the manual recovery write into a held workspace:
// a new version with the exact bytes and serial, the current-version fast
// path, and each refusal.
//
//nolint:cyclop,gocognit,maintidx // The suite covers the store and every refusal in one table.
func RunUnstoredInstall(t *testing.T, newWorld ChangeHoldFactory) {
	t.Helper()

	t.Run("exact file becomes the next version and clears no hold", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		svc, ns, ws, cur := heldWorkspaceWithState(t, w)
		body := `{"version":4,"lineage":"l1","serial":43,"outputs":{}}`
		rec := seedUnstoredReceipt(t, w, ws.ID.String(), body, "timely", "kept", "")
		entry := unstoredAudit(t, ns.Name, ws, "alice")
		version, err := svc.InstallUnstoredState(t.Context(), workspace.UnstoredInstall{
			Fence: ns.Fence(), Workspace: ws.ID, Expected: cur.ID, SHA256: rec.sha, Body: []byte(body),
			Job: lostJob, Phase: 0, Attempt: rec.attempt, Invocation: rec.invocation, Actor: "alice",
			Audit: entry,
		})
		if err != nil {
			t.Fatalf("InstallUnstoredState = %v", err)
		}
		if version.Serial != 43 || version.Lineage != "l1" || version.Status != workspace.StatusFinalized {
			t.Fatalf("version = %+v, want finalized serial 43 on lineage l1", version)
		}
		got, err := svc.Current(t.Context(), ws.ID)
		if err != nil || got.ID != version.ID || got.Serial != 43 {
			t.Fatalf("current = %+v, %v; want the recovery version", got, err)
		}
		if got.MD5 != cur.MD5 && got.Size != int64(len(body)) {
			t.Fatalf("stored size = %d, want exact %d bytes", got.Size, len(body))
		}
		r, err := svc.Open(t.Context(), got)
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, len(body))
		_, readErr := r.Read(buf)
		closeErr := r.Close()
		if readErr != nil && readErr.Error() != "EOF" {
			t.Fatal(readErr)
		}
		if closeErr != nil || string(buf) != body {
			t.Fatalf("stored bytes = %q, %v; want exact file", buf, closeErr)
		}
		if holds := w.CountHolds(t); holds != 1 {
			t.Fatalf("holds = %d, want the hold still open", holds)
		}

		// The receipt is stored and a second store is refused.
		second := rec
		_, err = svc.InstallUnstoredState(t.Context(), workspace.UnstoredInstall{
			Fence: ns.Fence(), Workspace: ws.ID, Expected: version.ID, SHA256: second.sha, Body: []byte(body),
			Job: lostJob, Phase: 0, Attempt: second.attempt, Invocation: second.invocation, Actor: "alice",
			Audit: entry,
		})
		if !errors.Is(err, workspace.ErrUnstoredStored) {
			t.Fatalf("second store = %v, want ErrUnstoredStored", err)
		}
	})

	t.Run("bytes that match the current version write no second version", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		svc, ns, ws, cur := heldWorkspaceWithState(t, w)
		body := originalHeldState
		rec := seedUnstoredReceipt(t, w, ws.ID.String(), body, "timely", "kept", "")
		entry := unstoredAudit(t, ns.Name, ws, "alice")
		version, err := svc.InstallUnstoredState(t.Context(), workspace.UnstoredInstall{
			Fence: ns.Fence(), Workspace: ws.ID, Expected: cur.ID, SHA256: rec.sha, Body: []byte(body),
			Job: lostJob, Phase: 0, Attempt: rec.attempt, Invocation: rec.invocation, Actor: "alice",
			Audit: entry,
		})
		if err != nil {
			t.Fatalf("InstallUnstoredState = %v", err)
		}
		got, err := svc.Current(t.Context(), ws.ID)
		if err != nil || got.ID != cur.ID || version.ID != cur.ID {
			t.Fatalf("current changed: %+v, want %s", got, cur.ID)
		}
	})

	t.Run("each refusal leaves the state unchanged", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			seed func(t *testing.T, w ChangeHoldWorld, wsID, curID, body string)
			want error
		}{
			{"late receipt", func(t *testing.T, w ChangeHoldWorld, wsID, _, body string) {
				t.Helper()
				seedUnstoredReceipt(t, w, wsID, body, "late", "kept", "")
			}, workspace.ErrUnstoredLate},
			{"already stored", func(t *testing.T, w ChangeHoldWorld, wsID, _, body string) {
				t.Helper()
				seedUnstoredReceipt(t, w, wsID, body, "timely", "kept", "sv-old")
			}, workspace.ErrUnstoredStored},
			{"no open hold", func(t *testing.T, w ChangeHoldWorld, wsID, _, body string) {
				t.Helper()
				seedUnstoredReceipt(t, w, wsID, body, "timely", "kept", "")
				w.Exec(t, "UPDATE change_holds SET ended_at_ms = 1, end_kind = 'released', "+
					"ended_by = 'alice', end_reason = 'checked' WHERE unit_id = '"+wsID+"'")
			}, workspace.ErrUnstoredNotHeld},
			{"job still runs", func(t *testing.T, w ChangeHoldWorld, wsID, _, body string) {
				t.Helper()
				seedUnstoredReceipt(t, w, wsID, body, "timely", "kept", "")
				w.Exec(t, "UPDATE jobs SET state = 'running' WHERE id = '"+lostJob+"'")
			}, workspace.ErrUnstoredNotHeld},
			{"part claim", func(t *testing.T, w ChangeHoldWorld, wsID, curID, body string) {
				t.Helper()
				seedUnstoredReceipt(t, w, wsID, body, "timely", "kept", "")
				w.Exec(t, "INSERT INTO workspace_claims (id, workspace_id, seq, base, addresses, principal, job_id, "+
					"trigger_name, state, started_at_ms, ended_at_ms, lease_ends_at_ms, renewed_at_ms, blocker_id, "+
					"overlap_address, last_client_serial, strict_case, refusal_case, plan_id, no_state) "+
					"VALUES ('clm-part', '"+wsID+"', 1, '"+curID+"', "+
					"'[\"null_resource.a\"]', 'alice', '"+lostJob+"', '', 'accepted', 1, 0, 0, 0, '', '', -1, '', '', 'pln-part', false)")
			}, workspace.ErrUnstoredClaimed},
			{"competing writer", func(t *testing.T, w ChangeHoldWorld, wsID, _, body string) {
				t.Helper()
				seedUnstoredReceipt(t, w, wsID, body, "timely", "kept", "")
				w.Exec(t, "INSERT INTO workspace_claims (id, workspace_id, seq, base, addresses, principal, job_id, "+
					"trigger_name, state, started_at_ms, ended_at_ms, lease_ends_at_ms, renewed_at_ms, blocker_id, "+
					"overlap_address, last_client_serial, strict_case, refusal_case, plan_id, no_state) "+
					"VALUES ('clm-other', '"+wsID+"', 1, '', '[]', 'bob', 'job-other', '', 'accepted', 1, 0, "+
					"0, 0, '', '', -1, 'whole-workspace', '', '', true)")
			}, workspace.ErrUnstoredNotHeld},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				w := newWorld(t)
				svc, ns, ws, cur := heldWorkspaceWithState(t, w)
				body := `{"version":4,"lineage":"l1","serial":2,"outputs":{}}`
				tc.seed(t, w, ws.ID.String(), cur.ID.String(), body)
				rec := receiptForJob(t, w, body)
				entry := unstoredAudit(t, ns.Name, ws, "alice")
				_, err := svc.InstallUnstoredState(t.Context(), workspace.UnstoredInstall{
					Fence: ns.Fence(), Workspace: ws.ID, Expected: cur.ID, SHA256: rec.sha, Body: []byte(body),
					Job: lostJob, Phase: 0, Attempt: rec.attempt, Invocation: rec.invocation, Actor: "alice",
					Audit: entry,
				})
				if !errors.Is(err, tc.want) {
					t.Fatalf("InstallUnstoredState = %v, want %v", err, tc.want)
				}
				got, err := svc.Current(t.Context(), ws.ID)
				if err != nil || got.ID != cur.ID {
					t.Fatalf("state changed on refusal: %+v, %v", got, err)
				}
			})
		}
	})

	t.Run("wrong digest, parent, lineage or serial", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			body string
			sha  string
			exp  workspace.StateVersionID
			want error
		}{
			{"digest differs", `{"version":4,"lineage":"l1","serial":2}`, "00", "", workspace.ErrInvalidState},
			{"wrong parent", `{"version":4,"lineage":"l1","serial":2}`, "", "sv-other", workspace.ErrUnstoredNotNext},
			{"serial not higher", `{"version":4,"lineage":"l1","serial":1}`, "", "", workspace.ErrUnstoredNotNext},
			{"other lineage", `{"version":4,"lineage":"l2","serial":2}`, "", "", workspace.ErrUnstoredNotNext},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				w := newWorld(t)
				svc, ns, ws, cur := heldWorkspaceWithState(t, w)
				body := tc.body
				rec := seedUnstoredReceipt(t, w, ws.ID.String(), body, "timely", "kept", "")
				sha := rec.sha
				if tc.sha != "" {
					sha = tc.sha
				}
				expected := cur.ID
				if tc.exp != "" {
					expected = tc.exp
				}
				entry := unstoredAudit(t, ns.Name, ws, "alice")
				_, err := svc.InstallUnstoredState(t.Context(), workspace.UnstoredInstall{
					Fence: ns.Fence(), Workspace: ws.ID, Expected: expected, SHA256: sha, Body: []byte(body),
					Job: lostJob, Phase: 0, Attempt: rec.attempt, Invocation: rec.invocation, Actor: "alice",
					Audit: entry,
				})
				if !errors.Is(err, tc.want) {
					t.Fatalf("InstallUnstoredState = %v, want %v", err, tc.want)
				}
			})
		}
	})

	t.Run("client-encrypted file keeps the exact bytes", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		svc, ns, ws, cur := heldWorkspaceWithState(t, w)
		body := `{"serial":43,"lineage":"l1","encrypted_data":{"ciphertext":"abc"}}`
		rec := seedUnstoredReceipt(t, w, ws.ID.String(), body, "timely", "kept", "")
		entry := unstoredAudit(t, ns.Name, ws, "alice")
		version, err := svc.InstallUnstoredState(t.Context(), workspace.UnstoredInstall{
			Fence: ns.Fence(), Workspace: ws.ID, Expected: cur.ID, SHA256: rec.sha, Body: []byte(body),
			Job: lostJob, Phase: 0, Attempt: rec.attempt, Invocation: rec.invocation, Actor: "alice",
			Audit: entry,
		})
		if err != nil {
			t.Fatalf("InstallUnstoredState = %v", err)
		}
		if version.Serial != 43 || version.ClientEncrypted != workspace.ClientEncryptedYes ||
			version.Size != int64(len(body)) {
			t.Fatalf("version = %+v, want encrypted serial 43 with exact size", version)
		}
		got, err := svc.Current(t.Context(), ws.ID)
		if err != nil || got.ID != version.ID {
			t.Fatalf("current = %+v, %v; want the recovery version", got, err)
		}
		r, err := svc.Open(t.Context(), got)
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, len(body))
		_, readErr := r.Read(buf)
		closeErr := r.Close()
		if readErr != nil && readErr.Error() != "EOF" {
			t.Fatal(readErr)
		}
		if closeErr != nil || string(buf) != body {
			t.Fatalf("stored bytes = %q, %v; want exact file", buf, closeErr)
		}
	})
}

type seededReceipt struct {
	attempt, invocation, sha string
}

//nolint:revive // The fixture returns the service and its namespace, workspace and current state.
func heldWorkspaceWithState(
	t *testing.T, w ChangeHoldWorld,
) (*workspace.Service, namespace.Namespace, workspace.Workspace, workspace.StateVersion) {
	t.Helper()
	s, ok := w.Workspaces.(authorizedWorkspaceStore)
	if !ok {
		t.Fatalf("no workspace store on %T", w.Workspaces)
	}
	cfg := workspaceConfigOver(t, s)
	svc, err := workspace.NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	ns, ws := holdWorkspace(t, w)
	if _, err := svc.Lock(ctx, ws.ID, "alice", "apply"); err != nil {
		t.Fatal(err)
	}
	cur := pushThrough(t, svc, ws.ID, 1, originalHeldState)
	if _, err := svc.Unlock(ctx, ws.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	w.Exec(t, "INSERT INTO jobs (id, namespace_id, unit_id, seq, state, wait, current_phase, current_changes, "+
		"current_operation, idempotency_key, version, body, created_at_ms, updated_at_ms, state_changed_at_ms) "+
		"VALUES ('"+lostJob+"', (SELECT id FROM namespaces WHERE name = 'acme'), '"+ws.ID.String()+"', 1, 'failed', "+
		"'', 0, false, '', '', 1, '{}', 1, 1, 1)")
	w.Exec(t, "INSERT INTO change_holds (unit_id, cause, job_id, phase, namespace_id, tool, operation_id, "+
		"claim_token, started_at_ms, opened_at_ms, open_code) VALUES ('"+ws.ID.String()+"', 'end-not-confirmed', '"+
		lostJob+"', 0, (SELECT id FROM namespaces WHERE name = 'acme'), 'opentofu', 'op-lost', 1, 1, 2, "+
		"'final-state-missing')")
	return svc, ns, ws, cur
}

//nolint:revive // The fixture names the timing and stored version; result stays explicit for the refused cases.
func seedUnstoredReceipt(
	t *testing.T, w ChangeHoldWorld, wsID, body, timing, result, stored string,
) seededReceipt {
	t.Helper()
	rec := insertUnstoredRow(t, w, wsID, body, timing, result, stored)

	return rec
}

func receiptForJob(t *testing.T, w ChangeHoldWorld, body string) seededReceipt {
	t.Helper()
	_ = w
	sum := sha256.Sum256([]byte(body))

	return seededReceipt{
		attempt: "att-0123456789abcdef0123456789abcdef", invocation: "inv-0123456789abcdef0123456789abcdef",
		sha: hex.EncodeToString(sum[:]),
	}
}

//nolint:revive // The fixture names every column that a receipt case sets.
func insertUnstoredRow(
	t *testing.T, w ChangeHoldWorld, wsID, body, timing, result, stored string,
) seededReceipt {
	t.Helper()
	attempt := "att-0123456789abcdef0123456789abcdef"
	invocation := "inv-0123456789abcdef0123456789abcdef"
	sum := sha256.Sum256([]byte(body))
	sha := hex.EncodeToString(sum[:])
	md5 := "5d41402abc4b2a76b9719d911017c592"
	itemKey := "ik-test"
	blobKey := "job/" + lostJob + "/unstored-state/" + attempt + "/" + invocation + "/ustw-x"
	reason := ""
	storedSize := "10"
	if result == "lost" {
		md5, itemKey, blobKey, reason, storedSize = "", "", "", "not-accepted", "NULL"
	}
	storedVersion := stored
	storedBy := ""
	if storedVersion != "" {
		storedBy = "alice"
	}
	nowMs := time.Now().UnixMilli()
	storedAt := strconv.FormatInt(nowMs, 10)
	if result == "lost" {
		storedAt = "NULL"
	}
	w.Exec(t, fmt.Sprintf(
		"INSERT INTO job_unstored_states (namespace_id, job_id, attempt_id, invocation_id, workspace_id, session_id, "+
			"step, claim_id, timing, result, reason, item_key, blob_key, stored_md5, stored_size, sha256, size, "+
			"received_at_ms, stored_at_ms, expires_at_ms, stored_version_id, stored_by) VALUES ("+
			"(SELECT id FROM namespaces WHERE name = 'acme'), '%s', '%s', '%s', '%s', 'ses-x', 'apply', "+
			"'op-lost/1', '%s', '%s', '%s', '%s', '%s', '%s', %s, '%s', %d, %d, %s, %d, '%s', '%s')",
		lostJob, attempt, invocation, wsID, timing, result, reason, itemKey, blobKey, md5, storedSize, sha, len(body),
		nowMs, storedAt, nowMs+int64(24*time.Hour/time.Millisecond), storedVersion, storedBy,
	))
	return seededReceipt{attempt: attempt, invocation: invocation, sha: sha}
}

//nolint:unparam // The audit actor is the person who stores the file.
func unstoredAudit(t *testing.T, ns namespace.Name, ws workspace.Workspace, actor string) audit.Entry {
	t.Helper()
	u, err := identity.UnitObject(workspace.InventoryTool, ws.Ref.Namespace, ws.Ref.Name.String())
	if err != nil {
		t.Fatal(err)
	}
	return audit.Entry{
		At: time.Now().UTC(), Namespace: ns, Subject: actor, IDPSubject: "", TokenID: "tok-alice",
		Action: string(identity.ActionUnitWrite), Object: u.String(), Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "127.0.0.1", UserAgent: "test", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "req-1", ObjectID: ws.ID.String(), PrevHash: "", Hash: "",
		Sequence: 0, FenceVersion: 0, Reason: "unstored-state store", PrincipalKind: string(identity.KindPerson),
		JobID: lostJob, Origin: nil,
	}
}
