package run_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/source/fileset/launcherfilestest"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// uploadLimits are the limits of the pool of the test.
func uploadLimits() protocol.FileSetLimits {
	return protocol.FileSetLimits{Manifest: 1 << 20, Tar: 1 << 20, Content: 1 << 20, File: 1 << 20, Entries: 100}
}

// filesServer is a server whose job has a file set.
type filesServer struct {
	*fakeServer

	manifest, tar []byte
	// answers are the first answers of the route of the tar file: a *session.Response, or
	// an error for a connection that breaks.
	answers []any
	// during runs while the tar file is on its way.
	during func(ctx context.Context) error

	mu    sync.Mutex
	calls []string
}

// newFilesServer returns a server whose job has a file set and one step that shows it.
func newFilesServer(tb testing.TB) *filesServer {
	tb.Helper()

	f := newFake(step("show", "sh", "-c", "cat main.tf net/live.tf && ./net/run && echo made > new"))
	s := &filesServer{
		fakeServer: f, manifest: nil, tar: nil, answers: nil, during: nil, mu: sync.Mutex{}, calls: nil,
	}
	s.give(launcherfilestest.Upload(tb, map[string]string{
		"main.tf": "the uploaded code\n", "net/live.tf": "->../main.tf", "net/run*": "#!/bin/sh\necho it runs\n",
	}))

	return s
}

// Download implements session.Downloader.
func (s *filesServer) Download(
	ctx context.Context, req *session.Request, w io.Writer, limit int64,
) (*session.Download, error) {
	s.mu.Lock()
	s.calls = append(s.calls, req.Path)
	s.mu.Unlock()

	var body []byte

	switch req.Path {
	case protocol.PathSessionFilesTar:
		body = s.tar

		if len(s.answers) != 0 {
			return s.failDownload(w)
		}

		if s.during != nil {
			if err := s.during(ctx); err != nil {
				return nil, err
			}
		}
	case protocol.PathSessionFilesManifest:
		body = s.manifest
	default:
		return &session.Download{Response: *refusal(400, protocol.ErrorInvalid), Header: noHeader, Written: 0}, nil
	}

	if req.Method != http.MethodGet || req.Header[protocol.HeaderProof] == "" {
		return &session.Download{Response: *refusal(400, protocol.ErrorInvalid), Header: noHeader, Written: 0}, nil
	}

	written, err := io.Copy(w, io.LimitReader(bytes.NewReader(body), limit+1))
	if err != nil {
		return nil, fmt.Errorf("write: %w", err)
	}

	return &session.Download{
		Response: session.Response{Status: 200, Body: nil, RetryAfter: 0}, Header: noHeader, Written: written,
	}, nil
}

// give makes upload the file set of the job.
func (s *filesServer) give(upload launcherfilestest.Archive) {
	s.manifest, s.tar = upload.Manifest, upload.Tar
	s.assignment.FileSet = &protocol.FileSet{
		Digest: "sha256:" + sum(string(s.manifest)), ManifestSize: int64(len(s.manifest)), TarSize: int64(len(s.tar)),
		Limits: uploadLimits(),
	}
}

func (s *filesServer) failDownload(w io.Writer) (*session.Download, error) {
	next := s.answers[0]
	s.answers = s.answers[1:]

	if resp, ok := next.(*session.Response); ok {
		return &session.Download{Response: *resp, Header: noHeader, Written: 0}, nil
	}

	// A connection that breaks after the first bytes.
	if _, err := w.Write(s.tar[:3]); err != nil {
		return nil, fmt.Errorf("write: %w", err)
	}

	return nil, errBroken
}

// filesRun returns the config of a run that gets its file set from s.
func filesRun(t *testing.T, s *filesServer, user stepUserOf) runConfig {
	t.Helper()

	s.version = runner.FileSetAssignmentVersion
	rc := config(t, s.fakeServer)
	run.ReadFileSetVersion(rc.Config)
	rc.Client.Transport = s

	user(t, rc)

	return rc
}

// checkNoFiles fails the test when the launcher left a file of the file set in its work
// directory, or started a step.
func checkNoFiles(t *testing.T, s *filesServer, rc runConfig) {
	t.Helper()

	if len(s.begun) != 0 {
		t.Errorf("the steps %q began with no file set", s.begun)
	}

	for _, pattern := range []string{"source-*", "checkout/*", stepchild.StagingName} {
		left, err := filepath.Glob(filepath.Join(rc.workDir, pattern))
		if err != nil {
			t.Fatalf("list the work directory: %v", err)
		}

		if len(left) != 0 {
			t.Errorf("the work directory still has %q", left)
		}
	}

	if open := openSources(t, rc.workDir); len(open) != 0 {
		t.Errorf("the launcher still has %q open", open)
	}
}

// TestFileSetPhase proves that a step runs in the uploaded files, with their modes and
// links, that the step can write there, and that a broken download starts again.
func TestFileSetPhase(t *testing.T) {
	t.Parallel()

	for name, user := range eachUser() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newFilesServer(t)
			s.answers = []any{errBroken}
			rc := filesRun(t, s, user)
			wantExit(t, rc, launcher.ExitOK)

			checkFileSetPhase(t, s, rc)
		})
	}
}

func checkFileSetPhase(t *testing.T, s *filesServer, rc runConfig) {
	t.Helper()

	if got := s.log("show"); !strings.Contains(got, "the uploaded code\nthe uploaded code\nit runs\n") {
		t.Errorf("log = %q, want the files of the upload", got)
	}

	if strings.Contains(s.log("show"), "the job has no code") {
		t.Error("the log says that the job has no code")
	}

	if s.finish == nil || !s.finish.Succeeded {
		t.Errorf("finish = %+v, want a success", s.finish)
	}

	if _, err := os.Lstat(filepath.Join(rc.workDir, stepchild.StagingName)); !os.IsNotExist(err) {
		t.Errorf("the staging directory = %v, want none", err)
	}

	want := []string{
		protocol.PathSessionFilesManifest, protocol.PathSessionFilesTar, protocol.PathSessionFilesTar,
	}
	if strings.Join(s.calls, " ") != strings.Join(want, " ") {
		t.Errorf("calls = %q, want %q", s.calls, want)
	}
}

// fileSetRefusal is a file set that the launcher refuses, with a part of the reason.
type fileSetRefusal struct {
	name   string
	change func(s *filesServer)
	reason string
}

func fileSetRefusals(tb testing.TB) []fileSetRefusal {
	tb.Helper()

	const (
		mismatch   = "the tar file does not match the manifest"
		badLimit   = "a limit of the pool is not in the range of this launcher"
		badDigest  = "the digest is not valid"
		outputFile = "the code has an entry at the path of an output of the plan"
	)

	return []fileSetRefusal{
		{"a tar file whose last byte differs", func(s *filesServer) { s.tar[len(s.tar)-1] ^= 1 }, mismatch},
		{"a tar file whose first byte differs", func(s *filesServer) { s.tar[0] ^= 1 }, mismatch},
		{"a longer tar file", func(s *filesServer) { s.tar = append(s.tar, 0) }, "the source has more than"},
		{"a shorter tar file", func(s *filesServer) { s.tar = s.tar[1:] }, "and the assignment says"},
		{
			"another size of the tar file", func(s *filesServer) {
				s.tar = append(s.tar, 0)
				s.assignment.FileSet.TarSize++
			}, "another size than the assignment says",
		},
		{"another manifest", func(s *filesServer) { s.manifest[1] ^= 1 }, "the manifest does not match the digest"},
		{
			"a manifest that is no manifest",
			func(s *filesServer) { s.give(launcherfilestest.Archive{Manifest: []byte("{}"), Tar: s.tar}) },
			"the file set is corrupt",
		},
		{"a shorter manifest", func(s *filesServer) { s.assignment.FileSet.ManifestSize++ }, "and the assignment says"},
		{"no digest", func(s *filesServer) { s.assignment.FileSet.Digest = "" }, badDigest},
		{"a digest in capitals", func(s *filesServer) {
			s.assignment.FileSet.Digest = "sha256:" + strings.Repeat("AB", 32)
		}, badDigest},
		{"a short digest", func(s *filesServer) { s.assignment.FileSet.Digest = "sha256:ab" }, badDigest},
		{"no size of the manifest", func(s *filesServer) { s.assignment.FileSet.ManifestSize = 0 }, "not above 0"},
		{"a negative size of the tar file", func(s *filesServer) { s.assignment.FileSet.TarSize = -1 }, "not above 0"},
		{
			"a manifest above its limit",
			func(s *filesServer) { s.assignment.FileSet.Limits.Manifest = 1 },
			"and the limit of the pool is 1",
		},
		{
			"a tar file above its limit",
			func(s *filesServer) { s.assignment.FileSet.Limits.Tar = 1 },
			"and the limit of the pool is 1",
		},
		{"no limit of the entries", func(s *filesServer) { s.assignment.FileSet.Limits.Entries = 0 }, badLimit},
		{
			"a limit above the launcher",
			func(s *filesServer) { s.assignment.FileSet.Limits.Manifest = 32<<20 + 1 },
			badLimit,
		},
		{"more files than the limit", func(s *filesServer) { s.assignment.FileSet.Limits.Entries = 1 }, "too-large"},
		{"a file above its limit", func(s *filesServer) { s.assignment.FileSet.Limits.File = 1 }, "too-large"},
		{"content above its limit", func(s *filesServer) { s.assignment.FileSet.Limits.Content = 1 }, "too-large"},
		{"no files", func(s *filesServer) { s.give(launcherfilestest.Upload(tb, nil)) }, "the directory has no files"},
		{"a file at an output", func(s *filesServer) {
			s.assignment.Steps = []protocol.Step{planStep("plan", "exit 0", output(planKind, "main.tf"))}
		}, outputFile},
		{"a link above an output", func(s *filesServer) {
			s.assignment.Steps = []protocol.Step{planStep("plan", "exit 0", output(planKind, "net/live.tf/plan"))}
		}, outputFile},
		{"a server with no tar file", func(s *filesServer) {
			s.answers = []any{refusal(404, protocol.ErrorNotFound)}
		}, "404"},
	}
}

// TestFileSetRefused proves that no step starts after a file set that is not the one of the
// assignment, that the phase has the reason, and that no file stays.
func TestFileSetRefused(t *testing.T) {
	t.Parallel()

	for _, tc := range fileSetRefusals(t) {
		for name, user := range eachUser() {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				t.Parallel()

				s := newFilesServer(t)
				tc.change(s)

				rc := filesRun(t, s, user)
				wantExit(t, rc, launcher.ExitSource)
				checkNoFiles(t, s, rc)

				if s.finish == nil || s.finish.Succeeded || !strings.HasPrefix(s.finish.Message, "file set: ") ||
					!strings.Contains(s.finish.Message, tc.reason) || strings.Contains(s.finish.Message, rc.workDir) {
					t.Errorf("finish = %+v, want a failure with %q and no path of the launcher", s.finish, tc.reason)
				}
			})
		}
	}
}

// TestFileSetWithNoUnpacker proves that a launcher with no implementation of the port
// refuses the assignment before a download.
func TestFileSetWithNoUnpacker(t *testing.T) {
	t.Parallel()

	s := newFilesServer(t)
	rc := filesRun(t, s, asLauncher)
	rc.FileSets = nil
	wantExit(t, rc, launcher.ExitSource)
	checkNoFiles(t, s, rc)

	if len(s.calls) != 0 || s.finish == nil ||
		!strings.Contains(s.finish.Message, "this launcher cannot unpack a file set") {
		t.Errorf("calls = %q, finish = %+v; want a refusal with no download", s.calls, s.finish)
	}
}

// TestNoTarFileAfterAWrongManifest proves that the launcher asks for the tar file only
// after the manifest matched the digest.
//
// Guard under test: the digest in writeFileSet. The unpacker checks it too.
func TestNoTarFileAfterAWrongManifest(t *testing.T) {
	t.Parallel()

	s := newFilesServer(t)
	s.manifest[1] ^= 1
	wantExit(t, filesRun(t, s, asLauncher), launcher.ExitSource)

	if len(s.calls) != 1 || s.calls[0] != protocol.PathSessionFilesManifest {
		t.Errorf("calls = %q, want one call for the manifest", s.calls)
	}
}

// TestFileSetNeedsAnEmptyCheckout proves that the launcher refuses a checkout with a file
// and a staging directory of an earlier launcher, and that it deletes neither.
func TestFileSetNeedsAnEmptyCheckout(t *testing.T) {
	t.Parallel()

	for _, dir := range []string{"checkout", stepchild.StagingName} {
		t.Run(dir, func(t *testing.T) {
			t.Parallel()

			s := newFilesServer(t)
			rc := filesRun(t, s, asLauncher)
			kept := filepath.Join(rc.workDir, dir, "kept")

			if err := os.MkdirAll(filepath.Dir(kept), 0o700); err != nil {
				t.Fatalf("make the directory: %v", err)
			}

			if err := os.WriteFile(kept, []byte("other"), 0o600); err != nil {
				t.Fatalf("write the file: %v", err)
			}

			wantExit(t, rc, launcher.ExitSource)

			if len(s.begun) != 0 {
				t.Errorf("the steps %q began", s.begun)
			}

			if _, err := os.Lstat(kept); err != nil {
				t.Errorf("the file of the earlier launcher: %v", err)
			}
		})
	}
}

// TestFileSetStops proves that a cancel and a lost claim end the download of a file set,
// and that no step starts after it.
func TestFileSetStops(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		renew  func() *session.Response
		code   launcher.ExitCode
		report bool
	}{
		{"cancel", func() *session.Response {
			return answer(200, &protocol.RenewResponse{
				ExpiresAt: credentialExpiry(), Lease: protocol.FromStd(time.Minute), Canceled: true, SessionOpen: false,
			})
		}, launcher.ExitSource, true},
		{"lost claim", func() *session.Response {
			return refusal(409, protocol.ErrorClaimLost)
		}, launcher.ExitClaimLost, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var started atomic.Bool

			s := newFilesServer(t)
			s.during = func(ctx context.Context) error {
				started.Store(true)

				return untilEnd(ctx)
			}
			s.renew = func(int) *session.Response {
				if started.Load() {
					return tc.renew()
				}

				return nil
			}

			rc := filesRun(t, s, asLauncher)
			run.SetSourceLimit(rc.Config, 20*time.Second)
			wantExit(t, rc, tc.code)
			checkNoFiles(t, s, rc)

			if (s.finish != nil) != tc.report {
				t.Errorf("finish = %+v, want a report: %t", s.finish, tc.report)
			}
		})
	}
}

// TestFileSetVersion checks the released protocol without enabling a newer
// launcher. A refusal must come before a download, a renewal or a step.
func TestFileSetVersion(t *testing.T) {
	t.Parallel()

	for v := 1; v <= runner.FileSetAssignmentVersion+1; v++ {
		t.Run(fmt.Sprintf("version %d", v), func(t *testing.T) {
			t.Parallel()

			s := newFilesServer(t)
			s.version = v
			cfg := config(t, s.fakeServer)
			cfg.Client.Transport = s

			code := launcher.ExitSource
			if v > runner.AssignmentVersion {
				code = launcher.ExitOK
			}

			wantExit(t, cfg, code)
			checkNoFiles(t, s, cfg)
			if len(s.calls) != 0 || s.renewals != 0 || s.finish == nil || s.finish.Succeeded ||
				!strings.Contains(s.finish.Message, fmt.Sprintf("version %d", v)) {
				t.Errorf("downloads %v, renewals %d, finish %+v, want a version refusal", s.calls, s.renewals, s.finish)
			}
		})
	}
}

func TestOrdinaryPlanVersions(t *testing.T) {
	t.Parallel()

	for v := 1; v <= runner.AssignmentVersion; v++ {
		t.Run(fmt.Sprintf("version %d", v), func(t *testing.T) {
			t.Parallel()

			f := newFake(step("ok", "true"))
			f.version = v
			wantExit(t, config(t, f), launcher.ExitOK)
			if len(f.begun) != 1 || f.finish == nil || !f.finish.Succeeded {
				t.Errorf("steps %q, finish %+v, want one successful step", f.begun, f.finish)
			}
		})
	}
}
