//nolint:exhaustruct_v5 // Optional fields keep their zero values.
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
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/internal/gitpack"
	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// codeAtTop is the content of main.tf at the top of the commit of codePack.
const codeAtTop = "the code at the top"

// codePack returns a pack with one commit and the ID of the commit. The commit has a
// file main.tf at its top, in infra and in infra/net, each with other content: infra
// has content. The link live leads to infra, the link nowhere to a file that does
// not exist, and mod is a submodule. With no content, the commit has no files.
func codePack(tb testing.TB, content string) (string, []byte) {
	tb.Helper()

	var (
		body  bytes.Buffer
		count uint32
	)

	add := func(typ gitpack.Type, text string) string {
		head := []byte{byte(typ)<<4 | byte(len(text)&0x0f)}
		for size := len(text) >> 4; size > 0; size >>= 7 {
			head[len(head)-1] |= 0x80
			head = append(head, byte(size&0x7f))
		}

		count++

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
	net := add(gitpack.Tree, entry("100644", "main.tf", add(gitpack.Blob, "the code of the network")))
	infra := add(gitpack.Tree, entry("100644", "main.tf", file)+entry("40000", "net", net))
	root := entry("40000", "infra", infra) +
		entry("120000", "live", add(gitpack.Blob, "infra")) +
		entry("100644", "main.tf", add(gitpack.Blob, codeAtTop)) +
		entry("160000", "mod", sum("a commit of another repository")) +
		entry("120000", "nowhere", add(gitpack.Blob, "missing"))

	if content == "" {
		root = ""
	}

	top := add(gitpack.Tree, root)
	commit := add(gitpack.Commit, "tree "+top+"\nauthor a <a@example.com> 1 +0000\n\nmessage\n")

	pack := binary.BigEndian.AppendUint32([]byte("PACK"), 2)
	pack = binary.BigEndian.AppendUint32(pack, count)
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
	f := newFake(show)
	giveCode(tb, f)

	return &codeServer{
		fakeServer: f, commit: f.assignment.Source.Commit, pack: f.code, hash: sum(string(f.code)), answers: nil,
		during: nil, mu: sync.Mutex{}, calls: 0,
	}
}

// giveCode gives the job of f the commit of codePack, with a code location in infra.
func giveCode(tb testing.TB, f *fakeServer) {
	tb.Helper()

	commit, pack := codePack(tb, "the code of the job")
	f.code = pack
	f.assignment.Source = &protocol.Source{
		Commit: commit, ObjectFormat: "sha256", PackSHA256: sum(string(pack)), PackSize: int64(len(pack)),
		Directory: "infra", Submodules: nil, LargeFiles: nil,
	}
}

// Download implements session.Downloader: it streams the code of the job.
func (f *fakeServer) Download(
	_ context.Context, _ *session.Request, w io.Writer, limit int64,
) (*session.Download, error) {
	written, err := io.Copy(w, io.LimitReader(bytes.NewReader(f.code), limit+1))
	if err != nil {
		return nil, fmt.Errorf("write: %w", err)
	}

	head := map[string]string{
		protocol.HeaderCommit: f.assignment.Source.Commit, protocol.HeaderPackSHA256: sum(string(f.code)),
	}

	return &session.Download{
		Response: session.Response{Status: 200, Body: nil, RetryAfter: 0},
		Header:   func(name string) string { return head[name] }, Written: written,
	}, nil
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

// noSubmodule are the lines in the job log for the submodule of codePack.
const noSubmodule = "dustpan-launcher: the code of this job is not complete: 1 submodule(s) and 0 Git LFS file(s) " +
	"have no content. The source filter of the namespace does not allow them, or the server cannot get them. " +
	"So the result of this job can be wrong: a plan can propose to delete resources that the missing code describes\n" +
	"dustpan-launcher: no content: submodule \"mod\"\n"

// TestCodeDirectory proves that a step starts in the directory of the code location, and
// that the directory of a step is relative to it. The top has other code.
func TestCodeDirectory(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ location, step, want string }{
		{"", "", codeAtTop},
		{"", "infra", "the code of the job"},
		{"infra", "", "the code of the job"},
		{"infra", ".", "the code of the job"},
		{"infra", "net", "the code of the network"},
		{"infra/net", "", "the code of the network"},
		{"live", "", "the code of the job"},
		{"live", "net", "the code of the network"},
	} {
		for name, user := range eachUser() {
			t.Run(tc.location+":"+tc.step+"/"+name, func(t *testing.T) {
				t.Parallel()

				c := newCodeServer(t)
				c.assignment.Source.Directory, c.assignment.Steps[0].Dir = tc.location, tc.step

				wantExit(t, sourceRun(t, c, user), launcher.ExitOK)

				if got := c.log("show"); !strings.Contains(got, tc.want) {
					t.Errorf("the step printed %q, want %q", got, tc.want)
				}

				// The commit has the submodule mod, and the source has no file of it.
				if got := c.stepLog("show"); strings.Count(got, noSubmodule) != 1 {
					t.Errorf("the log is %q, want one time %q", got, noSubmodule)
				}
			})
		}
	}
}

// TestLongStepDirectory proves that the launcher takes a path that is longer than the
// directory of a code location can be.
func TestLongStepDirectory(t *testing.T) {
	t.Parallel()

	for name, user := range eachUser() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c := newCodeServer(t)
			c.assignment.Source.Directory = ""
			c.assignment.Steps[0].Dir = strings.Repeat("./", 300) + "infra/net"

			wantExit(t, sourceRun(t, c, user), launcher.ExitOK)

			if got := c.log("show"); !strings.Contains(got, "the code of the network") {
				t.Errorf("the step printed %q, want the code of the network", got)
			}
		})
	}
}

// TestStepLeavesCodeDirectory proves that a step cannot start above the directory of the
// code location or in a directory that it does not have.
func TestStepLeavesCodeDirectory(t *testing.T) {
	t.Parallel()

	for _, dir := range []string{"..", "../infra", "net/../..", "/", "infra"} {
		for name, user := range eachUser() {
			t.Run(dir+"/"+name, func(t *testing.T) {
				t.Parallel()

				c := newCodeServer(t)
				c.assignment.Steps[0].Dir = dir

				wantExit(t, sourceRun(t, c, user), launcher.ExitOK)

				if c.finish == nil || c.finish.Succeeded || strings.Contains(c.log("show"), "the code") {
					t.Errorf("finish = %+v with the log %q, want a refused step", c.finish, c.log("show"))
				}
			})
		}
	}
}

// codeDirectory names the directory of the code location in the assignment.
func codeDirectory(dir string) func(c *codeServer) {
	return func(c *codeServer) { c.assignment.Source.Directory = dir }
}

// notClean is the reason for a directory that the launcher does not look for.
const notClean = "the directory is not a clean relative path"

// noCodeDirectory is the reason for a directory that the commit does not have.
const noCodeDirectory = "the directory of the code location is not in the source"

// sourceRefusal is a source that the launcher refuses, with a part of the reason.
type sourceRefusal struct {
	name   string
	change func(c *codeServer)
	reason string
}

func sourceRefusals(tb testing.TB) []sourceRefusal {
	tb.Helper()

	noFiles := func(c *codeServer) {
		c.commit, c.pack = codePack(tb, "")
		c.hash = sum(string(c.pack))

		src := c.assignment.Source
		src.Commit, src.PackSHA256, src.PackSize, src.Directory = c.commit, c.hash, int64(len(c.pack)), ""
	}

	return []sourceRefusal{
		{
			"a directory that the commit does not have", codeDirectory("prod"),
			noCodeDirectory + `: "prod": no such file or directory`,
		},
		{"a submodule as the directory", codeDirectory("mod"), noCodeDirectory},
		{"a commit with no files", noFiles, "the directory has no files"},
		{
			"a file as the directory", codeDirectory("infra/main.tf"),
			noCodeDirectory + `: "infra/main.tf": not a directory`,
		},
		{"a directory above", codeDirectory("../checkout"), notClean},
		{"an absolute directory", codeDirectory("/etc"), notClean},
		{"a directory that is not clean", codeDirectory("infra/../infra"), notClean},
		{"a dot as the directory", codeDirectory("."), notClean},
		{"a backslash in the directory", codeDirectory("infra\\net"), notClean},
		{"a zero byte in the directory", codeDirectory("infra\x00"), notClean},
		{"a long directory", codeDirectory(strings.Repeat("a", 513)), notClean},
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
				c.answers = []any{
					answer(409, &protocol.Error{Code: protocol.ErrorSourceFailed, Message: "", Supported: ""}),
				}
			}, "the server answered 409 " + protocol.ErrorSourceFailed,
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

	for _, tc := range sourceRefusals(t) {
		for name, user := range eachUser() {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				t.Parallel()

				c := newCodeServer(t)
				tc.change(c)

				rc := sourceRun(t, c, user)
				wantExit(t, rc, launcher.ExitSource)
				checkNoSource(t, c, rc)

				if c.finish != nil && strings.Contains(c.finish.Message, rc.workDir) {
					t.Errorf("the reason has a path of the launcher: %q", c.finish.Message)
				}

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

// TestALinkInPlaceOfTheCheckout proves that a link that a step of an earlier launcher left
// on the work directory sends no file to its target. With a step user, each entry is
// refused.
func TestALinkInPlaceOfTheCheckout(t *testing.T) {
	t.Parallel()

	for name, user := range eachUser() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c, target := newCodeServer(t), t.TempDir()
			rc := sourceRun(t, c, user)

			if err := os.Symlink(target, filepath.Join(rc.workDir, "checkout")); err != nil {
				t.Fatalf("make the link: %v", err)
			}

			wantExit(t, rc, launcher.ExitSandbox)

			if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 || len(c.begun) != 0 {
				t.Errorf("the target has %v (%v), the steps are %q; want nothing", entries, err, c.begun)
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
	rc.Client.Transport = struct{ session.Transport }{c.fakeServer}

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

// endsWith returns a download that sends nothing until its context ends, and puts the
// error of the first call into ended. The launcher can call again when the wait before a
// retry and the context end at the same time, so a later call must not block.
func endsWith(ended chan<- error) func(context.Context) error {
	return func(ctx context.Context) error {
		err := untilEnd(ctx)

		select {
		case ended <- err:
		default:
		}

		return err
	}
}

// noAnswer makes the download of c send nothing. The function that it returns fails the
// test when the download ended at its time limit, and not at once with the claim.
func noAnswer(t *testing.T, c *codeServer) func() {
	t.Helper()

	ended := make(chan error, 1)
	c.during = endsWith(ended)

	return func() {
		t.Helper()

		if err := <-ended; errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the download ended with %v, want its end with the claim", err)
		}
	}
}

// TestCodeAtTheOutputPath proves that no file of the commit becomes the plan of the phase:
// the launcher refuses code with an entry at the path of an output, before a step starts.
func TestCodeAtTheOutputPath(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ location, kind, path, entry string }{
		{"infra", planKind, "main.tf", "infra/main.tf"},
		{"infra", "plan-display", "net/main.tf", "infra/net/main.tf"},
		{"", planKind, "infra", "infra"},
		{"", planKind, "main.tf/plan", "main.tf"},
		// A link of the commit chooses the file that becomes the plan. An earlier step
		// can write that file later.
		{"", planKind, "nowhere", "nowhere"},
		{"", planKind, "nowhere/plan", "nowhere"},
		{"", planKind, "live/main.tf", "live"},
		{"", planKind, "live/plan", "live"},
		{"live", planKind, "main.tf", "live/main.tf"},
	} {
		for name, user := range eachUser() {
			t.Run(tc.location+":"+tc.path+"/"+name, func(t *testing.T) {
				t.Parallel()

				c := newCodeServer(t)
				s := planStep("plan", "exit 1", output(tc.kind, tc.path))
				s.AllowFailure = true
				c.assignment.Source.Directory = tc.location
				c.assignment.Steps = []protocol.Step{step("before", "sh", "-c", "echo made > missing"), s}

				rc := sourceRun(t, c, user)
				wantExit(t, rc, launcher.ExitSource)
				checkNoSource(t, c, rc)

				wantFailed(t, c.fakeServer, "the code has an entry at the path of an output of the plan")
				wantFailed(t, c.fakeServer, `: delete or rename "`+tc.entry+`" in the repository`)

				if len(c.planParts) != 0 || len(c.commits) != 0 {
					t.Errorf("the server got the parts %q", c.planParts)
				}
			})
		}
	}
}

// TestALostClaimFromTheSourceRoute proves that the launcher reports nothing after the
// server says at the download that the claim is lost.
func TestALostClaimFromTheSourceRoute(t *testing.T) {
	t.Parallel()

	c := newCodeServer(t)
	c.answers = []any{refusal(409, protocol.ErrorClaimLost)}
	rc := sourceRun(t, c, asLauncher)
	wantExit(t, rc, launcher.ExitClaimLost)
	checkNoSource(t, c, rc)

	if c.finish != nil || c.finishes != 0 {
		t.Errorf("finish = %+v after a lost claim, want none", c.finish)
	}
}

// renewDuringTheDownload makes c answer each renewal with resp after the start of the
// download. The launcher needs one good renewal before it asks for the source.
func renewDuringTheDownload(c *codeServer, resp func() *session.Response) {
	var started atomic.Bool

	wait := c.during
	c.during = func(ctx context.Context) error {
		started.Store(true)

		return wait(ctx)
	}
	c.renew = func(int) *session.Response {
		if started.Load() {
			return resp()
		}

		return nil
	}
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
			renewDuringTheDownload(c, func() *session.Response {
				return answer(200, &protocol.RenewResponse{
					ExpiresAt: credentialExpiry(), Lease: protocol.FromStd(time.Minute), Canceled: true, SessionOpen: false,
				})
			})
		}, launcher.ExitSource, "the job was canceled"},
		{"lost claim", func(c *codeServer, _ runConfig) {
			renewDuringTheDownload(c, func() *session.Response { return refusal(409, protocol.ErrorClaimLost) })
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
			launcher.ExitSource, "the source did not come in time: the download used ",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c := newCodeServer(t)

			// The download ends with the reason, and not only at the time limit.
			ended := make(chan error, 1)
			c.during = endsWith(ended)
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

// TestALostClaimDuringTheDownloadReadsNoPlan proves that an apply phase whose claim ends
// while its code is on the way reads no plan, starts no step and reports nothing.
func TestALostClaimDuringTheDownloadReadsNoPlan(t *testing.T) {
	t.Parallel()

	for name, user := range eachUser() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c := newCodeServer(t)
			givePlan(c.fakeServer)

			endedWithTheClaim := noAnswer(t, c)
			renewDuringTheDownload(c, func() *session.Response { return refusal(409, protocol.ErrorClaimLost) })

			rc := sourceRun(t, c, user)
			run.SetSourceLimit(rc.Config, 20*time.Second)
			wantExit(t, rc, launcher.ExitClaimLost)
			checkNoSource(t, c, rc)
			endedWithTheClaim()

			if c.streams != 0 || c.finish != nil {
				t.Errorf("the launcher read %d plans and sent finish = %+v, want none", c.streams, c.finish)
			}
		})
	}
}

// TestALostClaimDuringTheDownloadReportsAnEarlierChange proves that a new launcher whose
// claim ends while the code is on its way reports the change of an earlier launcher one
// time, says that the lease was lost, and starts no step.
func TestALostClaimDuringTheDownloadReportsAnEarlierChange(t *testing.T) {
	t.Parallel()

	c, rc := earlierChange(t)
	finishes := c.finishes

	endedWithTheClaim := noAnswer(t, c)
	renewDuringTheDownload(c, func() *session.Response { return refusal(409, protocol.ErrorClaimLost) })

	wantExit(t, rc, launcher.ExitClaimLost)
	endedWithTheClaim()

	if len(c.begun) != 0 || c.finishes != finishes+1 {
		t.Errorf("steps = %q, finishes = %d, want no new step and one result", c.begun, c.finishes-finishes)
	}

	want := protocol.Finish{Succeeded: true, Message: "", ResourcesLeft: nil, LeaseLost: true}
	if c.finish == nil || *c.finish != want {
		t.Errorf("finish = %+v, want %+v", c.finish, want)
	}
}

// earlierChange returns a run of an apply phase whose only step ended with success under an
// earlier launcher, whose code is still in the checkout.
func earlierChange(t *testing.T) (*codeServer, runConfig) {
	t.Helper()

	c := newCodeServer(t)
	c.assignment.Phase = "apply"
	c.assignment.Steps = []protocol.Step{changing(step("apply", "true"))}

	rc := sourceRun(t, c, asLauncher)
	run.SetSourceLimit(rc.Config, 20*time.Second)
	wantExit(t, rc, launcher.ExitOK)

	c.finish, c.begun = nil, nil

	return c, rc
}

// TestAFailedSourceStaysAFailure proves that a source that failed under a live claim gives
// one outcome: the launcher sends it again until the server answers, and the result after
// a lost claim is the same failure, although each step of an earlier launcher succeeded.
func TestAFailedSourceStaysAFailure(t *testing.T) {
	t.Parallel()

	for name, want := range map[string]launcher.ExitCode{
		"the server answers late": launcher.ExitSource, "the claim ends": launcher.ExitClaimLost,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c, rc := earlierChange(t)
			away := &silentFinish{codeServer: c, loses: want == launcher.ExitClaimLost, mu: sync.Mutex{}, sent: nil}
			rc.RenewEvery = 5 * time.Millisecond
			rc.Client.Transport = away

			wantExit(t, rc, want)

			if len(away.sent) <= silentFinishes || len(c.begun) != 0 {
				t.Errorf("finishes = %+v, steps = %q, want the long tries and no step", away.sent, c.begun)
			}

			for i, f := range away.sent {
				late := want == launcher.ExitClaimLost && i == len(away.sent)-1
				if f.Succeeded || f.LeaseLost != late || !strings.Contains(f.Message, "not empty") {
					t.Errorf("finish %d = %+v, want the failure of the source, with a lost lease = %t", i, f, late)
				}
			}
		})
	}
}

// silentFinishes is a number of finishes above the short retries of a call.
const silentFinishes = 6

// silentFinish does not answer the first finishes. With loses, it then refuses each
// renewal, and answers only a finish that says that the lease was lost.
type silentFinish struct {
	*codeServer

	loses bool
	mu    sync.Mutex
	sent  []protocol.Finish
}

// Do implements session.Transport.
func (s *silentFinish) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	switch {
	case req.Path == protocol.PathSessionRenew && s.loses && len(s.sent) >= silentFinishes:
		return refusal(409, protocol.ErrorClaimLost), nil
	case req.Path != protocol.PathSessionFinish:
		return s.codeServer.Do(ctx, req)
	}

	var f protocol.Finish
	if !decode(req.Body, &f) {
		return refusal(400, protocol.ErrorInvalid), nil
	}

	s.sent = append(s.sent, f)
	if len(s.sent) <= silentFinishes || s.loses && !f.LeaseLost {
		return nil, errNoServer
	}

	return s.codeServer.Do(ctx, req)
}

// TestTheEndOfTheLeaseEndsTheDownload proves that the launcher ends a download when its
// own clock says that the lease ended, with a server that renews no claim any more. No
// step starts and the launcher reports nothing: another runner can have the job.
func TestTheEndOfTheLeaseEndsTheDownload(t *testing.T) {
	t.Parallel()

	for name, user := range eachUser() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var (
				down atomic.Bool
				now  atomic.Int64
			)

			c := newCodeServer(t)
			endedWithTheClaim := noAnswer(t, c)
			wait := c.during
			c.during = func(ctx context.Context) error {
				down.Store(true)
				now.Store(int64(time.Hour))

				return wait(ctx)
			}
			c.renew = func(int) *session.Response {
				if down.Load() {
					return refusal(503, protocol.ErrorUnavailable)
				}

				return nil
			}

			rc := sourceRun(t, c, user)
			rc.Clock = func() (time.Duration, error) { return time.Duration(now.Load()), nil }
			run.SetSourceLimit(rc.Config, 20*time.Second)
			wantExit(t, rc, launcher.ExitClaimLost)
			checkNoSource(t, c, rc)
			endedWithTheClaim()

			if c.finish != nil {
				t.Errorf("finish = %+v after the end of the lease, want none", c.finish)
			}
		})
	}
}

// TestSourceSharesItsTime proves that the checkout has only the time that the download
// left, and that the reason names both parts.
func TestSourceSharesItsTime(t *testing.T) {
	t.Parallel()

	c := newCodeServer(t)
	// The last byte comes at the end of the time limit.
	c.during = func(ctx context.Context) error {
		<-ctx.Done()

		return nil
	}

	rc := sourceRun(t, c, asLauncher)
	run.SetSourceLimit(rc.Config, 50*time.Millisecond)
	wantExit(t, rc, launcher.ExitSource)
	checkNoSource(t, c, rc)

	if c.finish == nil || !strings.Contains(c.finish.Message, "and the checkout used ") ||
		strings.Contains(c.finish.Message, "and the checkout used 0s") {
		t.Errorf("finish = %+v, want the time of the checkout", c.finish)
	}
}

// TestNoSource proves that a plan with no source runs and that the log says that its
// checkout is empty.
func TestNoSource(t *testing.T) {
	t.Parallel()

	var log bytes.Buffer

	c := newFake(step("show", "true"), step("next", "true"))
	rc := config(t, c)
	rc.Logger = slog.New(slog.NewTextHandler(&log, nil))
	wantExit(t, rc, launcher.ExitOK)

	if !strings.Contains(log.String(), "the assignment has no source: the steps run in an empty checkout") {
		t.Errorf("the log is %q, want a line on the empty checkout", log.String())
	}

	if first, second := c.stepLog("show"), c.stepLog("next"); strings.Count(first, run.NoCodeLine) != 1 ||
		strings.Contains(second, run.NoCodeLine) {
		t.Errorf("the step logs are %q and %q, want one line on the missing code in the first", first, second)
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

// TestReasonOfAFailedSource proves that the report of the phase has the reason of the
// server for code that never comes, with no token, and that no log has the reason.
func TestReasonOfAFailedSource(t *testing.T) {
	t.Parallel()

	const reason = "the repository acme/infra does not exist"

	c := newCodeServer(t)
	c.answers = []any{answer(409, &protocol.Error{
		Code: protocol.ErrorSourceFailed, Message: reason + " " + handoff, Supported: "",
	})}

	rc := sourceRun(t, c, asLauncher)
	wantExit(t, rc, launcher.ExitSource)

	if c.finish == nil || c.finish.Message != "source: "+reason+" "+launcher.MaskText {
		t.Errorf("finish = %+v, want the reason of the server with no token", c.finish)
	}

	if log := rc.messages.String(); strings.Contains(log, reason) ||
		!strings.Contains(log, "the server answered 409 "+protocol.ErrorSourceFailed) {
		t.Errorf("the log is %q, want the status and the code only", log)
	}
}

// TestAProgramStartsWhereItsStepStarts proves that the program of an output has the
// directory of its step in the code of the job, so that it finds the plan file there.
func TestAProgramStartsWhereItsStepStarts(t *testing.T) {
	t.Parallel()

	for name, user := range eachUser() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c := newCodeServer(t)
			c.assignment.Phase = "plan"
			c.assignment.Source.Directory = "infra"
			c.assignment.Steps = []protocol.Step{
				planStep("plan", "printf %s '"+planText+"' > tfplan", output(planKind, planPath),
					programOutput("cat tfplan; pwd")),
			}

			rc := sourceRun(t, c, user)
			wantExit(t, rc, launcher.ExitOK)

			want := planText + filepath.Join(rc.workDir, "checkout", "infra") + "\n"
			if c.planParts[planKind] != planText || c.planParts[displayKind] != want {
				t.Errorf("parts = %q, want the plan and %q", c.planParts, want)
			}
		})
	}
}

// TestLongReasonOfAFailedSource proves that a long reason of the server does not make the
// report of the phase too long for the server.
//
// Guard under test: stepchild.OneReason in runWork.
func TestLongReasonOfAFailedSource(t *testing.T) {
	t.Parallel()

	c := newCodeServer(t)
	c.answers = []any{answer(409, &protocol.Error{
		Code: protocol.ErrorSourceFailed, Message: strings.Repeat("é\r\n", 5000), Supported: "",
	})}

	wantExit(t, sourceRun(t, c, asLauncher), launcher.ExitSource)

	if c.finish == nil || !strings.HasPrefix(c.finish.Message, "source: é??é") ||
		len(c.finish.Message) > len("source: ")+stepchild.MaxCheckoutReason || !utf8.ValidString(c.finish.Message) {
		t.Errorf("finish = %.80v, want one line of at most %d bytes", c.finish, stepchild.MaxCheckoutReason)
	}
}
