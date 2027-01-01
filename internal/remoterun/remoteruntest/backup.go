package remoteruntest

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/remoterun"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// BackupStore is what a SQL store gives the cases of the backup and of the
// purge of remote runs.
type BackupStore interface {
	Backend
	storetest.JobInventoryStore
	// PurgeWorkspace removes a deleted workspace for good.
	PurgeWorkspace(ctx context.Context, id workspace.ID, fence namespace.Fence, dueBy time.Time, e audit.Entry) error
}

// RunBackup proves that the remote runs and their configuration versions
// survive a portable export, its stage and its apply, and that no upload
// capability does.
func RunBackup(t *testing.T, newStore func(t *testing.T) BackupStore) {
	t.Helper()

	s := newStore(t)
	w := newRunWorld(t, s)
	w.mustRun(t)

	run, err := w.EndRemoteRun(t.Context(), w.end(), entry(w.acme), w.acme)
	if err != nil {
		t.Fatalf("end run: %v", err)
	}

	cv, err := w.GetConfigVersion(t.Context(), runConfig)
	if err != nil {
		t.Fatalf("read configuration version: %v", err)
	}

	pending := w.mustConfig(t, runConfig2)
	backedUp := w.acme
	files, sum, descs := storetest.PortableFiles(t, s)

	_, err = s.StagePortable(
		t.Context(),
		storetest.PortableOpener(files),
		backup.WantOf(sum),
		descs,
		storetest.StageAs(t, s),
	)
	if err != nil {
		t.Fatalf("stage the portable backup: %v", err)
	}

	// The version takes its content after the backup, so the backup holds it as
	// one that waits.
	if _, err = w.FinishConfigUpload(t.Context(), w.upload(runConfig2, "content"), backedUp); err != nil {
		t.Fatalf("upload after the backup: %v", err)
	}

	if err = s.ApplyStaging(t.Context()); err != nil {
		t.Fatalf("apply the staged backup: %v", err)
	}

	restored := backedUp
	restored.FailoverVersion++

	for id, body := range map[remoterun.ConfigVersionID]string{runConfig: "content", runConfig2: "other content"} {
		_, err = w.FinishConfigUpload(t.Context(), w.upload(id, body), restored)
		wantErr(t, "upload to "+string(id)+" with a capability of the backup", err, remoterun.ErrUploadDenied)
	}

	cv.UploadExpiresAt, pending.UploadExpiresAt = time.UnixMilli(0).UTC(), time.UnixMilli(0).UTC()
	w.wantConfig(t, cv)
	w.wantConfig(t, pending)
	w.wantRun(t, run)
}

// RunPurge proves that a purge of a workspace removes its runs and its
// configuration versions, and keeps those of another workspace.
func RunPurge(t *testing.T, newStore func(t *testing.T) BackupStore) {
	t.Helper()

	s := newStore(t)
	w := newRunWorld(t, s)
	w.mustRun(t)

	live := w.config(runConfig2)
	live.Workspace = w.wsAcme2

	if err := w.CreateConfigVersion(t.Context(), live, w.acme); err != nil {
		t.Fatalf("create configuration version: %v", err)
	}

	ref := workspace.Ref{Namespace: w.acme.Namespace, Name: network}
	deletion := inventory.Deletion{Entry: entry(w.acme), PurgeAfter: now().Add(time.Hour)}

	if err := w.DeleteWorkspace(t.Context(), ref, noState(t, w.wsAcme), w.acme, deletion); err != nil {
		t.Fatalf("delete workspace: %v", err)
	}

	if err := s.PurgeWorkspace(t.Context(), w.wsAcme, w.acme, time.Time{}, entry(w.acme)); err != nil {
		t.Fatalf("purge workspace: %v", err)
	}

	if _, err := w.GetConfigVersion(t.Context(), runConfig); !errors.Is(err, remoterun.ErrVersionNotFound) {
		t.Errorf("configuration version after the purge: %v, want ErrVersionNotFound", err)
	}

	if _, err := w.GetRemoteRun(t.Context(), runID); !errors.Is(err, remoterun.ErrNotFound) {
		t.Errorf("run after the purge: %v, want ErrNotFound", err)
	}

	w.wantConfig(t, live)
}
