package storetest

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
)

// RunSessionKeyBackup proves that a backup holds no session key version and
// that a restore leaves the ring empty, so the next reload of a running ring
// makes a new one. The factory is the one of RunItemKeyBackup. Its store must
// implement session.KeyStore.
func RunSessionKeyBackup(t *testing.T, newRig ItemKeyBackupFactory) {
	t.Helper()

	kek := make([]byte, 32)
	_, _ = rand.Read(kek)

	wrapper, err := secret.NewBuiltinWrapper(kek)
	if err != nil {
		t.Fatalf("wrapper: %v", err)
	}

	dir := t.TempDir()
	target := openBackupTarget(t, dir)

	in := ItemKeyBackupInput{Key: wrapper, Target: target}
	source := newRig(t, in)

	keys, ok := source.Store.(session.KeyStore)
	if !ok {
		t.Fatal("the store does not implement session.KeyStore")
	}

	ring := newBackupRing(t, keys, wrapper)
	_, err = ring.Rotate(
		t.Context(),
		sessionkeysvc.RotateRequest{Reason: "backup", RetireAll: false},
		sessionKeyEntry(),
	)
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}

	stored, err := keys.ListKeys(t.Context())
	if err != nil {
		t.Fatalf("ListKeys: %v", err)
	}

	if len(stored) != 2 {
		t.Fatalf("ListKeys = %d keys, %v; want 2", len(stored), err)
	}

	backupID := backup.ID(ident.NewID("bkp-"))
	if _, err = source.Backups.Run(t.Context(), backupID); err != nil {
		t.Fatalf("run backup: %v", err)
	}

	checkNoKeyInFiles(t, dir, stored)

	dest := newRig(t, in)
	destKeys, ok := dest.Store.(session.KeyStore)
	if !ok {
		t.Fatal("the store does not implement session.KeyStore")
	}

	newBackupRing(t, destKeys, wrapper)

	restoreID := backup.RestoreID(ident.NewID("rst-"))
	req := backup.RestoreRequest{
		BackupID: backupID, PreBackupID: "", CheckOnly: false, Force: false, RequestedBy: "tester",
		KeepAccessTables: false,
	}

	if err = dest.Restores.Start(t.Context(), restoreID, req); err != nil {
		t.Fatalf("start restore: %v", err)
	}

	waitItemKeyRestore(t, dest.Restores, restoreID)

	after, err := destKeys.ListKeys(t.Context())
	if err != nil {
		t.Fatalf("ListKeys after the restore: %v", err)
	}

	if len(after) != 0 {
		t.Fatalf("the restore left %d session keys, want none", len(after))
	}
}

// openBackupTarget opens the backup target in dir, and closes it at the end
// of the test.
func openBackupTarget(t *testing.T, dir string) *blobfs.Store {
	t.Helper()

	target, err := blobfs.Open(dir)
	if err != nil {
		t.Fatalf("open backup target: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := target.Close(); closeErr != nil {
			t.Errorf("close the backup target: %v", closeErr)
		}
	})

	return target
}

// newBackupRing returns a ring over keys, which makes the first version.
func newBackupRing(t *testing.T, keys session.KeyStore, wrapper secret.Wrapper) *sessionkeysvc.Ring {
	t.Helper()

	ring, err := sessionkeysvc.NewRing(t.Context(), sessionkeysvc.RingConfig{
		Store: keys, Wrapper: wrapper, Clock: time.Now,
		Setting: func(_ context.Context) (sessionkeysvc.RotationSetting, error) {
			return sessionkeysvc.RotationSetting{Layer: "default", Days: session.DefaultKeyRotationDays}, nil
		},
		Logger: slog.New(slog.DiscardHandler), SealCountLimit: 0,
	})
	if err != nil {
		t.Fatalf("NewRing: %v", err)
	}

	return ring
}

// sessionKeyEntry returns the entry template of an administrator.
func sessionKeyEntry() audit.Entry {
	return audit.Entry{
		At: time.Now(), Namespace: audit.ServerScope, Subject: "user:admin", IDPSubject: "", TokenID: "",
		Action: sessionkeysvc.ActionKeysRotated, Object: "session-keys", Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "", Origin: nil,
	}
}

// checkNoKeyIn fails t when body, the file path, holds the ID, the wrapped
// key or the wrapper ID of a version of stored.
func checkNoKeyIn(t *testing.T, path string, body []byte, stored []session.WrappedKey) {
	t.Helper()

	for i := range stored {
		k := &stored[i]
		for _, part := range [][]byte{[]byte(k.ID), k.Ciphertext, []byte(k.WrapperID)} {
			if bytes.Contains(body, part) {
				t.Errorf("the backup file %s holds a part of the session key %s", path, k.ID)
			}
		}
	}
}

// checkNoKeyInFiles fails t when a file under dir holds the ID, the wrapped
// key or the wrapper ID of a version of stored.
func checkNoKeyInFiles(t *testing.T, dir string, stored []session.WrappedKey) {
	t.Helper()

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open the backup directory: %v", err)
	}

	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the backup directory: %v", closeErr)
		}
	}()

	files := 0

	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}

		files++

		rel, relErr := filepath.Rel(dir, path)
		if relErr != nil {
			return fmt.Errorf("name %s under %s: %w", path, dir, relErr)
		}

		body, readErr := root.ReadFile(rel)
		if readErr != nil {
			return fmt.Errorf("read %s: %w", path, readErr)
		}

		checkNoKeyIn(t, path, body, stored)

		return nil
	})
	if err != nil {
		t.Fatalf("read the backup: %v", err)
	}

	if files == 0 {
		t.Fatal("the backup wrote no file")
	}
}
