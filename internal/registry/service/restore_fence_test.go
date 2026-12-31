package service_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/backup"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

const postgresEnv = "DUSTPAN_TEST_POSTGRES_URL"

// restoreStore is a SQL store with a restore, its namespaces and its registry.
type restoreStore interface {
	storetest.StagedAreaStore
	namespace.Store
	backup.Fencer
	Registry() registry.Store
	RegistryKeys() registry.KeyStore
}

func openSQLiteStore(t *testing.T) *sqlite.Store {
	t.Helper()

	s, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() { closeQuietly(s) })

	return s
}

func openPostgresStore(t *testing.T) *postgres.Store {
	t.Helper()

	base := os.Getenv(postgresEnv)
	if base == "" {
		t.Skip(postgresEnv + " is not set")
	}

	suffix := make([]byte, 8)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatalf("random schema name: %v", err)
	}

	name := "test_" + hex.EncodeToString(suffix)

	conn, err := pgx.Connect(t.Context(), base)
	if err != nil {
		t.Fatal("connect to the test database")
	}

	_, err = conn.Exec(t.Context(), "CREATE SCHEMA "+pgx.Identifier{name}.Sanitize())
	if closeErr := conn.Close(t.Context()); err != nil || closeErr != nil {
		t.Fatalf("create schema: %v", errors.Join(err, closeErr))
	}

	pgtest.DropSchemaAtCleanup(t, base, name)

	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("%s is not a URL", postgresEnv)
	}

	q := u.Query()
	q.Set("search_path", name)
	u.RawQuery = q.Encode()

	s, err := postgres.Open(t.Context(), u.String())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(s.Close)

	return s
}

// restoreAfterRead answers a namespace, and then runs restore one time before
// the caller gets the answer. So the caller holds the version of before the
// restore.
type restoreAfterRead struct {
	namespace.Store

	once    sync.Once
	restore func()
}

func (r *restoreAfterRead) GetNamespace(ctx context.Context, name namespace.Name) (namespace.Namespace, error) {
	ns, err := r.Store.GetNamespace(ctx, name)

	r.once.Do(r.restore)

	return ns, err
}

// TestPublishAcrossARestoreIsFenced proves that a publish that read its
// namespace before a restore records no release in the restored data, when the
// backup is one failover version older than the live data.
func TestPublishAcrossARestoreIsFenced(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"sqlite", func(t *testing.T) { t.Helper(); publishAcrossRestore(t, openSQLiteStore(t)) }},
		{"postgres", func(t *testing.T) { t.Helper(); publishAcrossRestore(t, openPostgresStore(t)) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.run(t)
		})
	}
}

// stageOlderBackup makes the namespace acme and stages a backup of it that is
// one failover version older than the live data.
func stageOlderBackup(t *testing.T, s restoreStore) storetest.StagedArea {
	t.Helper()

	ctx := t.Context()

	if err := s.CreateNamespace(ctx, namespaceOf(acme, namespace.NewID(), fixtureNow())); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	staged := storetest.StageRestoreArea(t, s)

	pre := staged.Swap
	pre.Step = backup.RestoreStepPreBackup

	if err := s.MarkRestoreApplying(ctx, pre, staged.ID, "bkp-pre", nil); err != nil {
		t.Fatalf("mark applying: %v", err)
	}

	// The live namespace is now one version ahead of the backup.
	if _, err := s.BumpFailoverVersions(ctx); err != nil {
		t.Fatalf("bump failover versions: %v", err)
	}

	return staged
}

// swapIn ends the restore of staged and leaves maintenance mode.
func swapIn(t *testing.T, s restoreStore, staged storetest.StagedArea) {
	t.Helper()

	if _, err := s.ApplyRestoreArea(t.Context(), staged.Swap, staged.Area, backup.PlainSwap(false)); err != nil {
		t.Fatalf("apply restore area: %v", err)
	}

	if err := s.SetState(t.Context(), maintenance.StateNormal); err != nil {
		t.Fatalf("leave maintenance mode: %v", err)
	}
}

func publishAcrossRestore(t *testing.T, s restoreStore) {
	t.Helper()

	ctx := t.Context()
	staged := stageOlderBackup(t, s)

	blobs, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blobs: %v", err)
	}

	t.Cleanup(func() { closeQuietly(blobs) })

	cfg := configAudit(newMemStore(), blobs, nil, fixtureNow(), auditSinks{
		aud: newMemAudit(), logger: slog.New(slog.DiscardHandler), onFail: func() {},
	})
	cfg.Store, cfg.Keys, cfg.Namespaces = s.Registry(), s.RegistryKeys(), s

	uploads, err := service.New(cfg)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	caller := callerOf(subject)

	upload, err := uploads.Stage(ctx, caller, acme, bytes.NewReader(moduleZip(t, []moduleFile{
		{name: "main.tf", body: "x", link: false},
	})))
	if err != nil {
		t.Fatalf("stage: %v", err)
	}

	cfg.Namespaces = &restoreAfterRead{Store: s, once: sync.Once{}, restore: func() { swapIn(t, s, staged) }}

	svc, err := service.New(cfg)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	_, err = svc.PublishModule(ctx, caller, service.ModulePublishRequest{
		Namespace: acme, NamespaceID: "", Name: "vpc", System: "aws", Version: "1.0.0", Upload: upload.Token,
	})
	if !errors.Is(err, namespace.ErrFenced) {
		t.Errorf("publish across the restore: err = %v, want ErrFenced", err)
	}

	releases, err := s.Registry().List(ctx, moduleAddr(acme))
	if err != nil && !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("list releases: %v", err)
	}

	if len(releases) != 0 {
		t.Errorf("releases after the restore = %d, want 0", len(releases))
	}
}
