package runnerproxysvc_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/runnerproxysvc"
	"opendustpan.org/opendustpan/pkg/runner"
)

// TestListenSocketRefusesHostilePaths is the denial test of the path of the
// proxy socket. No hostile path gets a listener, and a file that exists keeps
// its content.
//
// Guard under test: CheckSocketPath in ListenSocket. When it is removed, the
// relative path and the path with ".." bind.
func TestListenSocketRefusesHostilePaths(t *testing.T) {
	t.Parallel()

	dir := socketDir(t)
	file := filepath.Join(dir, "file")

	if err := os.WriteFile(file, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(dir, "link")
	if err := os.Symlink(filepath.Join(dir, "target"), link); err != nil {
		t.Fatal(err)
	}

	for name, path := range map[string]string{
		"empty":         "",
		"relative":      "socket-test-relative.sock",
		"parent":        dir + "/x/../p.sock",
		"existing file": file,
		"symbolic link": link,
		"too long":      dir + "/" + strings.Repeat("a", 104),
		"no directory":  dir + "/missing/p.sock",
	} {
		ln, err := runnerproxysvc.ListenSocket(t.Context(), path)
		if err == nil {
			t.Errorf("%s: ListenSocket(%q) listens, want an error", name, path)

			if cerr := ln.Close(); cerr != nil {
				t.Errorf("close: %v", cerr)
			}

			continue
		}

		if name != "no directory" && !errors.Is(err, runnerproxysvc.ErrSocketPath) {
			t.Errorf("%s: ListenSocket(%q) = %v, want ErrSocketPath", name, path, err)
		}
	}

	if info, err := os.Lstat(file); err != nil || !info.Mode().IsRegular() || info.Size() != int64(len("keep")) {
		t.Errorf("the file = %v, %v; want it not changed", info, err)
	}

	if _, err := os.Lstat(filepath.Join(dir, "target")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the target of the link exists: %v", err)
	}
}

// TestCoordinatorSocketOfAClaim checks the socket of a proxied claim: the
// steps get the address of the forwarder, the spec names a socket in a
// directory that only the owner can enter, other users cannot connect to the
// socket, and the directory goes when the phase ends.
func TestCoordinatorSocketOfAClaim(t *testing.T) {
	t.Parallel()

	dir := socketDir(t)
	sb := newFakeSandbox(runner.IsolationFirecracker)

	co := runnerproxysvc.NewCoordinator(sb, openerFor(inspectRule(testHost, 443)), dir, nil)

	ph, err := co.Start(t.Context(), claimWith(newLogBuf()))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	p := proxyOf(t, sb.spec(t))
	if p.addr != "127.0.0.1:3128" {
		t.Errorf("the steps get %q, want the address of the forwarder", p.addr)
	}

	claimDir := filepath.Dir(p.socket)
	if filepath.Dir(claimDir) != dir || !strings.HasPrefix(filepath.Base(claimDir), "plan-") {
		t.Errorf("the socket %q is not in a directory of the claim in %q", p.socket, dir)
	}

	if info, serr := os.Lstat(claimDir); serr != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("directory of the claim = %v, %v; want mode 0700", info, serr)
	}

	if info, serr := os.Lstat(p.socket); serr != nil || info.Mode().Perm()&0o007 != 0 {
		t.Errorf("socket = %v, %v; want no right for other users", info, serr)
	}

	sb.handle(t).End(0)

	if _, err = ph.Wait(t.Context()); err != nil {
		t.Errorf("Wait: %v", err)
	}

	wantEmptyDir(t, dir)
}

// wantEmptyDir checks that no directory of a claim is left in dir.
func wantEmptyDir(t *testing.T, dir string) {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Errorf("the socket directory holds %v, %v; want nothing", entries, err)
	}
}

// TestCoordinatorOneOperationTwoSockets checks that two claims of one
// operation in one socket directory get two sockets. A stopped runner can
// leave the first directory, and the next claim must still start.
//
// Guard under test: the random part of the directory name.
func TestCoordinatorOneOperationTwoSockets(t *testing.T) {
	t.Parallel()

	dir := socketDir(t)
	sockets := map[string]bool{}

	for range 2 {
		sb := newFakeSandbox(runner.IsolationGVisor)
		co := runnerproxysvc.NewCoordinator(sb, openerFor(inspectRule(testHost, 443)), dir, nil)

		ph, err := co.Start(t.Context(), claimWith(newLogBuf()))
		if err != nil {
			t.Fatalf("Start: %v", err)
		}

		sockets[sb.spec(t).ProxySocket] = true

		t.Cleanup(func() {
			sb.handle(t).End(0)

			if _, werr := ph.Wait(context.Background()); werr != nil {
				t.Errorf("Wait: %v", werr)
			}
		})
	}

	if len(sockets) != 2 {
		t.Errorf("sockets %v, want two", sockets)
	}
}

// TestCoordinatorRefusesHostileSocketInput is the denial test of the inputs of
// the socket path. Each one ends the claim before the sandbox starts, and
// leaves nothing in the socket directory.
//
// Guards under test: validOperationID, checkSocketDir and the check of
// Spec.ProxySocket in Start. When one is removed, its rows start a sandbox or
// give another error.
func TestCoordinatorRefusesHostileSocketInput(t *testing.T) {
	t.Parallel()

	dir := socketDir(t)

	open := socketDir(t)

	info, err := os.Lstat(open)
	if err != nil {
		t.Fatal(err)
	}

	// Another user can write to this directory.
	if err = os.Chmod(open, info.Mode().Perm()|0o002); err != nil {
		t.Fatal(err)
	}

	linked := socketDir(t)

	link := filepath.Join(socketDir(t), "link")
	if err = os.Symlink(linked, link); err != nil {
		t.Fatal(err)
	}

	// The group of another user can write to this directory.
	group := socketDir(t)
	if err = os.Chmod(group, info.Mode().Perm()|0o020); err != nil {
		t.Fatal(err)
	}

	// This directory is private, but other users can replace it: they can
	// write to its parent, which has no sticky bit.
	below := filepath.Join(open, "sub")
	if err = errors.Join(os.Mkdir(below, 0o700), os.Mkdir(filepath.Join(linked, "sub"), 0o700)); err != nil {
		t.Fatal(err)
	}

	file := filepath.Join(socketDir(t), "file")
	if err = os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	tests := map[string]struct {
		dir, operation, socket string
		want                   error
	}{
		"empty operation":     {dir, "", "", runnerproxysvc.ErrOperationID},
		"parent":              {dir, "..", "", runnerproxysvc.ErrOperationID},
		"separator":           {dir, "../x", "", runnerproxysvc.ErrOperationID},
		"line break":          {dir, "a\nb", "", runnerproxysvc.ErrOperationID},
		"null byte":           {dir, "a\x00b", "", runnerproxysvc.ErrOperationID},
		"not ASCII":           {dir, "opé", "", runnerproxysvc.ErrOperationID},
		"too long":            {dir, strings.Repeat("a", 65), "", runnerproxysvc.ErrOperationID},
		"no socket directory": {"", "op", "", runnerproxysvc.ErrSocketDir},
		"relative directory":  {"sockets", "op", "", runnerproxysvc.ErrSocketDir},
		"working directory":   {".", "op", "", runnerproxysvc.ErrSocketDir},
		"not clean":           {dir + "/../" + filepath.Base(dir), "op", "", runnerproxysvc.ErrSocketDir},
		"file as directory":   {file, "op", "", runnerproxysvc.ErrSocketDir},
		"missing directory":   {dir + "/missing", "op", "", runnerproxysvc.ErrSocketDir},
		"linked directory":    {link, "op", "", runnerproxysvc.ErrSocketDir},
		"open directory":      {open, "op", "", runnerproxysvc.ErrSocketDir},
		"group can write":     {group, "op", "", runnerproxysvc.ErrSocketDir},
		"parent of others":    {below, "op", "", runnerproxysvc.ErrSocketDir},
		"link in a parent":    {filepath.Join(link, "sub"), "op", "", runnerproxysvc.ErrSocketDir},
		"socket in the spec":  {dir, "op", "/run/docker.sock", runnerproxysvc.ErrSpecSocket},
	}

	for name, tt := range tests {
		sb := newFakeSandbox(runner.IsolationGVisor)
		log := newLogBuf()
		claim := claimWith(log)
		claim.Operation, claim.Spec.ProxySocket = tt.operation, tt.socket

		_, err := runnerproxysvc.NewCoordinator(sb, openerFor(inspectRule(testHost, 443)), tt.dir, nil).
			Start(t.Context(), claim)
		if !errors.Is(err, runnerproxysvc.ErrClaimFailed) || !errors.Is(err, tt.want) {
			t.Errorf("%s: Start = %v, want ErrClaimFailed and %v", name, err, tt.want)
		}

		if sb.starts.Load() != 0 {
			t.Errorf("%s: the sandbox started", name)
		}

		if got := log.text(); got != blockedPrefix+"- -: start-failed\n" {
			t.Errorf("%s: job log %q", name, got)
		}
	}

	wantEmptyDir(t, dir)
	wantEmptyDir(t, below)
}

// TestCoordinatorNoSocketWithoutRules checks that a claim with no proxy rules
// gets no socket and needs no socket directory.
func TestCoordinatorNoSocketWithoutRules(t *testing.T) {
	t.Parallel()

	sb := newFakeSandbox(runner.IsolationGVisor)

	ph, err := runnerproxysvc.NewCoordinator(sb, openerFor(), "", nil).Start(t.Context(), claimWith(newLogBuf()))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	if got := sb.spec(t); got.ProxySocket != "" || got.Env != nil {
		t.Errorf("spec %+v, want no proxy socket and no variable", got)
	}

	sb.handle(t).End(0)

	if _, err = ph.Wait(t.Context()); err != nil {
		t.Errorf("Wait: %v", err)
	}
}

// TestCoordinatorRefusesTheDirectoryOfAnotherUser checks the owner of the
// socket directory and of its parents. The owner of a directory can rename the
// directory of a claim and put another socket in its place.
//
// Guards under test: the two owner checks. When one is removed, its row starts
// a sandbox or gives another error.
func TestCoordinatorRefusesTheDirectoryOfAnotherUser(t *testing.T) {
	t.Parallel()

	// A user that is not root does not own this directory of the system.
	dirs := map[string]string{"system directory": "/usr"}

	if os.Geteuid() == 0 {
		const other = 65534

		owned, parent := socketDir(t), socketDir(t)
		below := filepath.Join(parent, "sub")

		err := errors.Join(os.Mkdir(below, 0o700), os.Chown(owned, other, other), os.Chown(parent, other, other))
		if err != nil {
			t.Fatal(err)
		}

		dirs = map[string]string{"directory": owned, "parent": below}
	}

	for name, dir := range dirs {
		sb := newFakeSandbox(runner.IsolationGVisor)

		_, err := runnerproxysvc.NewCoordinator(sb, openerFor(inspectRule(testHost, 443)), dir, nil).
			Start(t.Context(), claimWith(newLogBuf()))
		if !errors.Is(err, runnerproxysvc.ErrSocketDir) || sb.starts.Load() != 0 {
			t.Errorf("%s: Start = %v with %d starts, want ErrSocketDir and none", name, err, sb.starts.Load())
		}
	}
}

// TestCoordinatorRemovesTheDirectoryOfAFailedBind checks that a claim whose
// socket path is too long leaves nothing in the socket directory.
//
// Guard under test: the removal in listenForClaim after a failed listen.
func TestCoordinatorRemovesTheDirectoryOfAFailedBind(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(socketDir(t), strings.Repeat("d", 90))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	sb := newFakeSandbox(runner.IsolationGVisor)

	_, err := runnerproxysvc.NewCoordinator(sb, openerFor(inspectRule(testHost, 443)), dir, nil).
		Start(t.Context(), claimWith(newLogBuf()))
	if !errors.Is(err, runnerproxysvc.ErrSocketPath) || sb.starts.Load() != 0 {
		t.Errorf("Start = %v with %d starts, want ErrSocketPath and none", err, sb.starts.Load())
	}

	wantEmptyDir(t, dir)
}

// TestParentProblem checks the owner and the mode of a parent of the socket
// directory for a runner that is not root, also when the test runs as a user
// that cannot change an owner.
//
// Guards under test: the two checks in parentProblem.
func TestParentProblem(t *testing.T) {
	t.Parallel()

	const self, other = 1000, 2000

	for name, tt := range map[string]struct {
		mode fs.FileMode
		uid  int
		ok   bool
	}{
		"root":                        {fs.ModeDir | 0o755, 0, true},
		"the runner":                  {fs.ModeDir | 0o700, self, true},
		"sticky directory of root":    {fs.ModeDir | fs.ModeSticky | 0o777, 0, true},
		"another user":                {fs.ModeDir | 0o755, other, false},
		"sticky directory of another": {fs.ModeDir | fs.ModeSticky | 0o777, other, false},
		"others can write":            {fs.ModeDir | 0o757, 0, false},
		"the group can write":         {fs.ModeDir | 0o775, 0, false},
	} {
		if got := runnerproxysvc.ParentProblemForTest(tt.mode, tt.uid, self); (got == "") != tt.ok {
			t.Errorf("%s: problem = %q, want accepted: %v", name, got, tt.ok)
		}
	}
}

// TestSocketParentsFromTheRoot checks that the error names the first parent
// that other users can change, counted from the root. Everything below it is in
// their hands, so a check of a lower path proves nothing.
func TestSocketParentsFromTheRoot(t *testing.T) {
	t.Parallel()

	upper := socketDir(t)
	lower := filepath.Join(upper, "lower")
	dir := filepath.Join(lower, "dir")

	err := errors.Join(os.Mkdir(lower, 0o700), os.Mkdir(dir, 0o700))
	for _, open := range []string{lower, upper} {
		// The group can write, and the directory has no sticky bit.
		info, serr := os.Stat(open)
		if serr != nil {
			t.Fatal(serr)
		}

		err = errors.Join(err, os.Chmod(open, info.Mode().Perm()|0o020))
	}

	if err != nil {
		t.Fatal(err)
	}

	claim := claimWith(newLogBuf())

	_, err = runnerproxysvc.NewCoordinator(
		newFakeSandbox(runner.IsolationGVisor), openerFor(inspectRule(testHost, 443)), dir, nil,
	).Start(t.Context(), claim)
	if !errors.Is(err, runnerproxysvc.ErrSocketDir) || !strings.Contains(err.Error(), strconv.Quote(upper)) {
		t.Errorf("Start = %v, want ErrSocketDir that names %q", err, upper)
	}
}
