package run_test

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/source/gitpack"
)

// codePack returns a pack with one commit, whose directory infra has the file
// main.tf with content, and the ID of the commit.
func codePack(tb testing.TB, content string) (string, []byte) {
	tb.Helper()

	var body bytes.Buffer

	add := func(typ gitpack.Type, text string) string {
		head := []byte{byte(typ)<<4 | byte(len(text)&0x0f)}
		for size := len(text) >> 4; size > 0; size >>= 7 {
			head[len(head)-1] |= 0x80
			head = append(head, byte(size&0x7f))
		}

		body.Write(head)

		w := zlib.NewWriter(&body)
		if _, err := io.WriteString(w, text); err != nil {
			tb.Fatalf("deflate: %v", err)
		}

		if err := w.Close(); err != nil {
			tb.Fatalf("deflate: %v", err)
		}

		names := map[gitpack.Type]string{gitpack.Commit: "commit", gitpack.Tree: "tree", gitpack.Blob: "blob"}

		return sum(names[typ] + " " + strconv.Itoa(len(text)) + "\x00" + text)
	}

	entry := func(mode, name, id string) string {
		raw, err := hex.DecodeString(id)
		if err != nil {
			tb.Fatalf("ID %q: %v", id, err)
		}

		return mode + " " + name + "\x00" + string(raw)
	}

	file := add(gitpack.Blob, content)
	infra := add(gitpack.Tree, entry("100644", "main.tf", file))
	top := add(gitpack.Tree, entry("40000", "infra", infra))
	commit := add(gitpack.Commit, "tree "+top+"\nauthor a <a@example.com> 1 +0000\n\nmessage\n")

	pack := binary.BigEndian.AppendUint32([]byte("PACK"), 2)
	pack = binary.BigEndian.AppendUint32(pack, 4)
	pack = append(pack, body.Bytes()...)
	end := sha256.Sum256(pack)

	return commit, append(pack, end[:]...)
}

// codeServer is a fakeServer that streams the source of the job.
type codeServer struct {
	*fakeServer

	commit string
	pack   []byte
	// hash is the header with the hash of the pack.
	hash string
	// answers come before the pack, one for each call. An error is a call with no
	// answer.
	answers []any
	// during runs while the pack is on its way.
	during func(ctx context.Context) error

	mu    sync.Mutex
	calls int
}

// newCodeServer returns a server whose job has a source and one step that prints the
// file of the source. The assignment names the hash and the size of the pack.
func newCodeServer(tb testing.TB) *codeServer {
	tb.Helper()

	show := step("show", "cat", "main.tf")
	show.Dir = "infra"

	commit, pack := codePack(tb, "the code of the job")
	f := newFake(show)
	f.assignment.Source = &protocol.Source{
		Commit: commit, ObjectFormat: "sha256", PackSHA256: sum(string(pack)), PackSize: int64(len(pack)),
		Directory: "infra", Submodules: nil, LargeFiles: nil,
	}

	return &codeServer{
		fakeServer: f, commit: commit, pack: pack, hash: sum(string(pack)), answers: nil, during: nil,
		mu: sync.Mutex{}, calls: 0,
	}
}

// Download implements session.Downloader.
func (c *codeServer) Download(
	ctx context.Context, req *session.Request, w io.Writer, limit int64,
) (*session.Download, error) {
	c.mu.Lock()
	n := c.calls
	c.calls++
	c.mu.Unlock()

	if req.Method != http.MethodGet || req.Path != protocol.PathSessionSource ||
		req.Header[protocol.HeaderProof] == "" {
		return &session.Download{Response: *refusal(400, protocol.ErrorInvalid), Header: noHeader, Written: 0}, nil
	}

	if n < len(c.answers) {
		if resp, ok := c.answers[n].(*session.Response); ok {
			return &session.Download{Response: *resp, Header: noHeader, Written: 0}, nil
		}

		// A connection that breaks after the first bytes.
		if _, err := w.Write(c.pack[:3]); err != nil {
			return nil, fmt.Errorf("write: %w", err)
		}

		return nil, errBroken
	}

	if c.during != nil {
		if err := c.during(ctx); err != nil {
			return nil, err
		}
	}

	written, err := io.Copy(w, io.LimitReader(bytes.NewReader(c.pack), limit+1))
	if err != nil {
		return nil, fmt.Errorf("write: %w", err)
	}

	head := map[string]string{protocol.HeaderCommit: c.commit, protocol.HeaderPackSHA256: c.hash}

	return &session.Download{
		Response: session.Response{Status: 200, Body: nil, RetryAfter: 0},
		Header:   func(name string) string { return head[name] }, Written: written,
	}, nil
}

// errBroken is a connection that broke.
var errBroken = errors.New("the connection broke")

// noHeader is an answer with no header of the source.
func noHeader(string) string { return "" }

// notReady is the answer while the server gets the code.
func notReady(wait time.Duration) *session.Response {
	resp := refusal(409, protocol.ErrorSourceNotReady)
	resp.RetryAfter = wait

	return resp
}

// stepUserOf sets the user of the steps of a run.
type stepUserOf func(t *testing.T, rc runConfig)

// asLauncher makes the steps run as the user of the launcher.
func asLauncher(t *testing.T, _ runConfig) { t.Helper() }

// sourceRun returns the config of a run that gets its source from c, with the user of
// the steps from user.
func sourceRun(t *testing.T, c *codeServer, user stepUserOf) runConfig {
	t.Helper()

	rc := config(t, c.fakeServer)
	rc.Client.Transport = c

	user(t, rc)

	return rc
}

// checkNoSource fails the test when the launcher left a file of the pack or of the
// checkout in its work directory, or started a step.
func checkNoSource(t *testing.T, c *codeServer, rc runConfig) {
	t.Helper()

	if len(c.begun) != 0 {
		t.Errorf("the steps %q began with no source", c.begun)
	}

	for _, pattern := range []string{"source-*", "checkout/*"} {
		left, err := filepath.Glob(filepath.Join(rc.workDir, pattern))
		if err != nil {
			t.Fatalf("list the work directory: %v", err)
		}

		if len(left) != 0 {
			t.Errorf("the work directory still has %q", left)
		}
	}
}

// openSources returns the files of a source in dir that a descriptor of this process
// still has. A system with no /proc has none.
func openSources(t *testing.T, dir string) []string {
	t.Helper()

	links, err := filepath.Glob("/proc/self/fd/*")
	if err != nil {
		t.Fatalf("list the descriptors: %v", err)
	}

	var open []string

	for _, link := range links {
		// A descriptor of another test can end before the read.
		if name, err := os.Readlink(link); err == nil && strings.HasPrefix(name, filepath.Join(dir, "source-")) {
			open = append(open, name)
		}
	}

	return open
}

// eachUser gives the user of the launcher and a step user of its own.
func eachUser() map[string]stepUserOf {
	return map[string]stepUserOf{"user of the launcher": asLauncher, "step user": withStepUser}
}

// TestSourcePhase proves that a step runs in the code of the commit, after a wait for
// the server and a call that broke. No file of the pack has a name when the step runs.
func TestSourcePhase(t *testing.T) {
	t.Parallel()

	for name, user := range eachUser() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c := newCodeServer(t)
			// The server did not have the pack at the exchange.
			c.assignment.Source.PackSHA256, c.assignment.Source.PackSize = "", 0
			c.answers = []any{notReady(7 * time.Second), notReady(time.Hour), errBroken}

			rc := sourceRun(t, c, user)

			var waits []time.Duration

			rc.Sleep = func(_ context.Context, d time.Duration) bool {
				waits = append(waits, d)

				return true
			}

			var left []string

			c.begin = func(string) *session.Response {
				found, err := filepath.Glob(filepath.Join(rc.workDir, "source-*"))
				if err != nil {
					t.Errorf("list the work directory: %v", err)
				}

				left = slices.Concat(found, openSources(t, rc.workDir))

				return nil
			}

			wantExit(t, rc, launcher.ExitOK)

			if got := c.log("show"); !strings.Contains(got, "the code of the job") {
				t.Errorf("the step printed %q, want the file of the commit", got)
			}

			if len(waits) != 3 || waits[0] != 7*time.Second || waits[1] != runner.MinLease {
				t.Errorf("the waits are %v, want 7s, the longest wait and the wait of the retry", waits)
			}

			if len(left) != 0 {
				t.Errorf("a file of the source is open or has a name when the step runs: %q", left)
			}
		})
	}
}

// sourceRefusal is a source that the launcher refuses, with a part of the reason.
type sourceRefusal struct {
	name   string
	change func(c *codeServer)
	reason string
}

func sourceRefusals() []sourceRefusal {
	return []sourceRefusal{
		{"more bytes", func(c *codeServer) { c.assignment.Source.PackSize-- }, "the source has more than"},
		{"fewer bytes", func(c *codeServer) { c.assignment.Source.PackSize++ }, "and the assignment says"},
		{
			"another hash than the assignment", func(c *codeServer) { c.assignment.Source.PackSHA256 = sum("other") },
			"is not the hash of the assignment",
		},
		{
			"another hash than the header",
			func(c *codeServer) { c.hash = sum("other") },
			"is not the hash that the server sent",
		},
		{"no hash in the header", func(c *codeServer) { c.hash = "" }, "is not the hash that the server sent"},
		{"another commit", func(c *codeServer) { c.commit = sum("other") }, "the server sent another commit"},
		{
			"a size above the limit", func(c *codeServer) { c.assignment.Source.PackSize = 2<<30 + 1 },
			"the pack has 2147483649 bytes, and the limit is 2147483648",
		},
		{
			"a hash and no size",
			func(c *codeServer) { c.assignment.Source.PackSize = 0 },
			"only a part of the hash and the size",
		},
		{
			"a size and no hash",
			func(c *codeServer) { c.assignment.Source.PackSHA256 = "" },
			"only a part of the hash and the size",
		},
		{
			"an unknown format",
			func(c *codeServer) { c.assignment.Source.ObjectFormat = "md5" },
			"the object format is not",
		},
		{
			"a commit that the pack does not have",
			func(c *codeServer) { c.commit = sum("other"); c.assignment.Source.Commit = c.commit },
			"the source is corrupt",
		},
		{
			"the server has no code", func(c *codeServer) {
				c.answers = []any{refusal(409, protocol.ErrorSourceFailed)}
			}, protocol.ErrorSourceFailed,
		},
		{
			"a hidden character in the reason", func(c *codeServer) {
				c.answers = []any{answer(409, &protocol.Error{
					Code: protocol.ErrorSourceFailed, Message: "a\u202eb\nc", Supported: "",
				})}
			}, "a?b?c",
		},
		{
			"no server", func(c *codeServer) {
				c.answers = []any{
					errBroken,
					errBroken,
					errBroken,
					errBroken,
					errBroken,
					errBroken,
					errBroken,
					errBroken,
				}
			}, "the server is not available",
		},
	}
}

// TestHostileDownload proves that no step starts after a source that is not the source
// of the assignment, that the phase has the reason, and that no file stays.
func TestHostileDownload(t *testing.T) {
	t.Parallel()

	for _, tc := range sourceRefusals() {
		for name, user := range eachUser() {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				t.Parallel()

				c := newCodeServer(t)
				tc.change(c)

				rc := sourceRun(t, c, user)
				wantExit(t, rc, launcher.ExitSource)
				checkNoSource(t, c, rc)

				if c.finish == nil || c.finish.Succeeded || !strings.HasPrefix(c.finish.Message, "source: ") ||
					!strings.Contains(c.finish.Message, tc.reason) {
					t.Errorf("finish = %+v, want a failure with %q", c.finish, tc.reason)
				}
			})
		}
	}
}

// TestSourceKeepsOtherFiles proves that a checkout directory with a file fails the phase,
// and that the launcher does not delete a file that it did not write.
func TestSourceKeepsOtherFiles(t *testing.T) {
	t.Parallel()

	for name, user := range eachUser() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c := newCodeServer(t)
			rc := sourceRun(t, c, user)
			other := filepath.Join(rc.workDir, "checkout", "other")

			// The file comes after the launcher made the directory.
			c.during = func(context.Context) error { return os.WriteFile(other, []byte("x"), 0o600) }

			wantExit(t, rc, launcher.ExitSource)

			if _, err := os.Stat(other); err != nil || len(c.begun) != 0 {
				t.Errorf("the other file: %v, the steps: %q; want the file and no step", err, c.begun)
			}

			if c.finish == nil || !strings.Contains(c.finish.Message, "not empty") {
				t.Errorf("finish = %+v, want the reason", c.finish)
			}
		})
	}
}

// TestSourceRemovesAFailedCheckout proves that the directory of a checkout that failed
// goes away with what it holds.
func TestSourceRemovesAFailedCheckout(t *testing.T) {
	t.Parallel()

	for name, user := range eachUser() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c := newCodeServer(t)
			c.commit = strings.Repeat("0", len(c.commit))
			c.assignment.Source.Commit = c.commit

			rc := sourceRun(t, c, user)
			wantExit(t, rc, launcher.ExitSource)

			if _, err := os.Stat(filepath.Join(rc.workDir, "checkout")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the checkout after a failure: %v, want none", err)
			}
		})
	}
}

// TestSourceNeedsADownloader proves that a transport that cannot stream fails the phase.
func TestSourceNeedsADownloader(t *testing.T) {
	t.Parallel()

	c := newCodeServer(t)
	rc := config(t, c.fakeServer)

	wantExit(t, rc, launcher.ExitSource)
	checkNoSource(t, c, rc)

	if !strings.Contains(c.finish.Message, "the transport cannot stream a source") {
		t.Errorf("finish = %+v, want the reason", c.finish)
	}
}

// untilEnd waits for the end of ctx, as a stream that sends nothing.
func untilEnd(ctx context.Context) error {
	<-ctx.Done()

	return fmt.Errorf("stream: %w", ctx.Err())
}

// TestSourceStops proves that a cancel, a lost claim, a stop of the launcher and the time
// limit end a download that sends nothing, and that no step starts.
func TestSourceStops(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		change func(c *codeServer, rc runConfig)
		code   launcher.ExitCode
		reason string
	}{
		{"cancel", func(c *codeServer, _ runConfig) {
			c.renew = func(int) *session.Response {
				return answer(200, &protocol.RenewResponse{ExpiresAt: credentialExpiry(), Canceled: true, SessionOpen: false})
			}
		}, launcher.ExitSource, "the job was canceled"},
		{"lost claim", func(c *codeServer, _ runConfig) {
			c.renew = func(int) *session.Response { return refusal(409, protocol.ErrorClaimLost) }
		}, launcher.ExitClaimLost, ""},
		{
			"stop", func(c *codeServer, rc runConfig) {
				stop, wait := make(chan struct{}), c.during
				rc.Stop = stop
				// The stop comes while the pack is on its way.
				c.during = func(ctx context.Context) error {
					close(stop)

					return wait(ctx)
				}
			}, launcher.ExitSource,
			"the launcher got a stop signal",
		},
		{
			"time limit", func(_ *codeServer, rc runConfig) { run.SetSourceLimit(rc.Config, 50*time.Millisecond) },
			launcher.ExitSource, "the source did not come in time",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c := newCodeServer(t)

			// The download ends with the reason, and not only at the time limit.
			ended := make(chan error, 1)
			c.during = func(ctx context.Context) error {
				err := untilEnd(ctx)
				ended <- err

				return err
			}
			rc := sourceRun(t, c, asLauncher)
			run.SetSourceLimit(rc.Config, 20*time.Second)
			tc.change(c, rc)

			wantExit(t, rc, tc.code)
			checkNoSource(t, c, rc)

			if err := <-ended; errors.Is(err, context.DeadlineExceeded) != (tc.name == "time limit") {
				t.Errorf("the download ended with %v", err)
			}

			if tc.reason == "" {
				if c.finish != nil {
					t.Errorf("finish = %+v after a lost claim, want none", c.finish)
				}

				return
			}

			if c.finish == nil || !strings.Contains(c.finish.Message, tc.reason) {
				t.Errorf("finish = %+v, want %q", c.finish, tc.reason)
			}
		})
	}
}

// TestSourceRenewal proves that the launcher renews its claim while the pack is on its
// way: the download ends only after the third renewal.
func TestSourceRenewal(t *testing.T) {
	t.Parallel()

	c := newCodeServer(t)
	third := make(chan struct{})
	c.renew = func(n int) *session.Response {
		if n == 3 {
			close(third)
		}

		return nil
	}
	c.during = func(ctx context.Context) error {
		select {
		case <-third:
			return nil
		case <-ctx.Done():
			return fmt.Errorf("no third renewal: %w", ctx.Err())
		}
	}

	rc := sourceRun(t, c, asLauncher)
	run.SetSourceLimit(rc.Config, 20*time.Second)
	wantExit(t, rc, launcher.ExitOK)
}

// stepUserSets are the capability sets of a launcher with a step user.
func stepUserSets() (runner.CapabilitySets, error) { return runner.StepUserCapabilities(), nil }
