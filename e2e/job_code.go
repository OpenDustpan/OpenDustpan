//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/internal/sourcesvc"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	portsource "opendustpan.org/opendustpan/pkg/source"
)

// The code location that GiveJobCode writes into a job. No Git host has it: the
// snapshot is ready, so the server fetches nothing.
const (
	jobCodeConnection = "e2e-code"
	jobCodeRepository = "acme/infra"
	jobCodeRef        = "main"
)

// jobCode is the code of a job: one commit and its pack.
type jobCode struct {
	commit string
	pack   []byte
}

// sourceParts are the stores of a snapshot and of its key.
type sourceParts struct {
	names     namespace.Store
	keys      secret.KeyStore
	snapshots source.Store
}

// GiveJobCode gives the stored job id the code of one commit with files, by path. It
// writes a ready snapshot with the store and the sealer of the server, and the code
// location of the job. The start of a job names no commit yet, and the launcher refuses
// a phase that changes resources and has no code.
//
// It stops the server and starts it again, so call it before a runner claims the job.
// It needs E2E_SERVER=binary.
func (e *Env) GiveJobCode(ctx context.Context, tb testing.TB, id string, files map[string]string) {
	tb.Helper()

	code := packJobCode(ctx, tb, files)

	e.StopServer(ctx, tb)

	if err := e.storeJobCode(ctx, id, code); err != nil {
		tb.Fatalf("store the code of the job %s: %v", id, err)
	}

	e.StartServer(ctx, tb)

	e.editStoredJob(ctx, tb, id, jobEdit{
		unitID: "",
		body:   func(stored string) string { return locatedJobBody(tb, stored, code.commit) },
	})
}

// storeJobCode writes the snapshot of code for the job id. The server is stopped.
func (e *Env) storeJobCode(ctx context.Context, id string, code jobCode) (err error) {
	parts, shut, err := e.openSourceParts(ctx)
	if err != nil {
		return err
	}

	defer func() { err = errors.Join(err, shut()) }()

	ns, err := parts.names.GetNamespace(ctx, Namespace)
	if err != nil {
		return fmt.Errorf("get the namespace: %w", err)
	}

	// The filter allows no submodule and no large file, as in a namespace that never set it.
	var filter portsource.Filter

	snapshot, _, err := parts.snapshots.Begin(ctx, source.Request{
		Namespace: Namespace, Connection: jobCodeConnection, Repository: jobCodeRepository,
		Commit: code.commit, Format: source.FormatSHA1, Filter: filter,
	}, id, ns.Fence())
	if err != nil {
		return fmt.Errorf("begin the snapshot: %w", err)
	}

	sum := sha256.Sum256(code.pack)
	pack := source.Pack{
		Blob: source.NewPackBlob(), SHA256: hex.EncodeToString(sum[:]), Size: int64(len(code.pack)),
	}

	blobs, err := e.newJobCodeBlobs(parts, ns.PrimaryInstallation)
	if err != nil {
		return err
	}

	ref := sourcesvc.Ref{
		NamespaceID: snapshot.NamespaceID, Namespace: Namespace, Snapshot: snapshot.ID, Blob: pack.Blob,
	}

	if err = blobs.Put(ctx, ref, bytes.NewReader(code.pack)); err != nil {
		return fmt.Errorf("store the pack: %w", err)
	}

	if err = parts.snapshots.Complete(ctx, snapshot.ID, pack, ns.Fence()); err != nil {
		return fmt.Errorf("complete the snapshot: %w", err)
	}

	return nil
}

// newJobCodeBlobs returns the sealed packs over the blob store of the server, with the
// key-encryption key of the suite. The server is at installation.
func (e *Env) newJobCodeBlobs(parts sourceParts, installation namespace.InstallationName) (*sourcesvc.Blobs, error) {
	wrapper, err := secret.NewBuiltinWrapper([]byte(testKeyEncryptionKey))
	if err != nil {
		return nil, fmt.Errorf("key-encryption key: %w", err)
	}

	names, err := namespace.NewService(namespace.Config{
		Store: parts.names, Installation: installation, Now: time.Now,
	})
	if err != nil {
		return nil, fmt.Errorf("namespace service: %w", err)
	}

	secrets, err := secret.NewService(secret.Config{
		Keys: parts.keys, Wrapper: wrapper, Namespaces: names, Now: time.Now, MaxBatchBytes: 0,
	})
	if err != nil {
		return nil, fmt.Errorf("secret service: %w", err)
	}

	blobs, err := sourcesvc.NewBlobs(e.blobs, secrets, noRefusals{})
	if err != nil {
		return nil, fmt.Errorf("pack blobs: %w", err)
	}

	return blobs, nil
}

// openSourceParts opens the database of the stopped binary server.
func (e *Env) openSourceParts(ctx context.Context) (sourceParts, func() error, error) {
	none := sourceParts{names: nil, keys: nil, snapshots: nil}

	switch e.store {
	case StoreSQLite:
		st, err := sqlite.Open(ctx, strings.TrimPrefix(e.backendCfg.dbURL, "sqlite:"))
		if err != nil {
			return none, nil, fmt.Errorf("open the stopped database: %w", err)
		}

		return sourceParts{names: st, keys: st, snapshots: st.SourceSnapshots()}, st.Close, nil
	case StorePostgres:
		st, err := postgres.Open(ctx, e.backendCfg.dbURL)
		if err != nil {
			return none, nil, fmt.Errorf("open the stopped database: %w", err)
		}

		shut := func() error { st.CloseContext(ctx); return nil }

		return sourceParts{names: st, keys: st, snapshots: st.SourceSnapshots()}, shut, nil
	default:
		return none, nil, fmt.Errorf("%w: %s", errUnknownStore, e.store)
	}
}

// locatedJobBody returns the stored body of a job with a code location at commit.
func locatedJobBody(tb testing.TB, stored, commit string) string {
	tb.Helper()

	// UseNumber keeps each number as the body wrote it.
	dec := json.NewDecoder(strings.NewReader(stored))
	dec.UseNumber()

	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		tb.Fatalf("decode the job body: %v", err)
	}

	spec, ok := doc["spec"].(map[string]any)
	if !ok {
		tb.Fatal("the job body has no spec")
	}

	spec["location"] = map[string]any{
		"connection": jobCodeConnection, "repository": jobCodeRepository, "ref": jobCodeRef,
		"directory": "", "revision": commit,
	}

	out, err := json.Marshal(doc)
	if err != nil {
		tb.Fatalf("encode the job body: %v", err)
	}

	return string(out)
}

// packJobCode commits files to a new repository with the git program and returns the
// commit and the pack of all its objects.
func packJobCode(ctx context.Context, tb testing.TB, files map[string]string) jobCode {
	tb.Helper()

	dir := tb.TempDir()

	for name, text := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			tb.Fatalf("make the directory of %s: %v", name, err)
		}

		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			tb.Fatalf("write %s: %v", name, err)
		}
	}

	jobCodeGit(tb, exec.CommandContext(ctx, "git", "init", "--quiet", "--object-format=sha1"), dir)
	jobCodeGit(tb, exec.CommandContext(ctx, "git", "add", "--all"), dir)
	jobCodeGit(tb, exec.CommandContext(ctx, "git", "commit", "--quiet", "--message=code"), dir)

	head := jobCodeGit(tb, exec.CommandContext(ctx, "git", "rev-parse", "HEAD"), dir)
	packer := exec.CommandContext(ctx, "git", "pack-objects", "--revs", "--stdout", "-q")
	packer.Stdin = bytes.NewReader(head)

	return jobCode{commit: strings.TrimSpace(string(head)), pack: jobCodeGit(tb, packer, dir)}
}

// jobCodeGit runs cmd in dir with no configuration of the machine and returns its output.
func jobCodeGit(tb testing.TB, cmd *exec.Cmd, dir string) []byte {
	tb.Helper()

	var stderr bytes.Buffer

	cmd.Dir, cmd.Stderr = dir, &stderr
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=e2e", "GIT_AUTHOR_EMAIL=e2e@example.com",
		"GIT_COMMITTER_NAME=e2e", "GIT_COMMITTER_EMAIL=e2e@example.com",
	}

	out, err := cmd.Output()
	if err != nil {
		tb.Fatalf("%s: %v\n%s", strings.Join(cmd.Args, " "), err, stderr.String())
	}

	return out
}
