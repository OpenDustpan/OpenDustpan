package stepchild_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// fake is a System that records its calls.
type fake struct {
	unpacker stepchild.FileSetUnpacker
	hardened int
	umasks   []int
	kills    []string
	killErr  error
	files    map[uintptr]*os.File
}

func (f *fake) system() stepchild.System {
	return stepchild.System{
		Harden: func() error { f.hardened++; return nil },
		Umask:  func(m int) int { f.umasks = append(f.umasks, m); return 0 },
		Kill: func(pid int, sig syscall.Signal) error {
			f.kills = append(f.kills, strconv.Itoa(pid)+" "+sig.String())

			return f.killErr
		},
		Euid: os.Geteuid,
		File: f.file,
	}
}

// file returns the file that a test gives for a descriptor, or nil.
func (f *fake) file(fd uintptr, _ string) *os.File { return f.files[fd] }

// call runs the child with args, the standard input stdin and the environment
// env. It returns the exit code, the standard output and the standard error.
func call(f *fake, env []string, stdin string, args ...string) result {
	var out, errOut bytes.Buffer

	code := stepchild.Main(args, &errOut, &stepchild.IO{
		Stdin: strings.NewReader(stdin), Stdout: &out, Environ: env, Sys: f.system(), Files: f.unpacker,
	})

	return result{code: code, out: out.String(), stderr: errOut.String()}
}

// result is the outcome of one run of the child.
type result struct {
	code        int
	out, stderr string
}

// exitCode runs the child and returns its exit code.
func exitCode(f *fake, stdin string, args ...string) int {
	return call(f, nil, stdin, args...).code
}

// tree makes a step root with the step directory s-0 and a link out of it.
func tree(t *testing.T) string {
	t.Helper()

	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")

	for _, d := range []string{root, outside, filepath.Join(root, "s-0", "profile")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	return root
}

// outsideOf returns the directory next to the step root that the links of the
// tests point to.
func outsideOf(root string) string {
	return filepath.Join(filepath.Dir(root), "outside")
}

// entries returns the names below dir, for the check that a refusal changed
// nothing.
func entries(t *testing.T, dir string) string {
	t.Helper()

	var names []string

	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}

		info, ierr := d.Info()
		if ierr != nil {
			return fmt.Errorf("info %s: %w", p, ierr)
		}

		names = append(names, p+" "+info.Mode().String())

		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}

	return strings.Join(names, "\n")
}

// TestStepChildRefuses is the table of the allowlist and of the hostile
// inputs. Each row ends with exit code 1, one line on standard error and no
// change of the tree.
//
// Removal test: remove the allowlist of the operation name, and the row chmod
// changes a mode.
func TestStepChildRefuses(t *testing.T) {
	t.Parallel()

	root := tree(t)
	outside := outsideOf(root)

	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	if err := os.WriteFile(filepath.Join(root, "file"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	sdir := filepath.Join(root, "s-0")
	big := strings.Repeat("a", stepchild.MaxWriteBytes+1)

	tests := []struct {
		name  string
		env   []string
		stdin string
		args  []string
	}{
		{"an unknown operation", nil, "", []string{"frobnicate", root, "home"}},
		{"chmod", nil, "", []string{"chmod", root, "0777"}},
		{"no operation", nil, "", nil},
		{"a non-empty environment", []string{"LD_PRELOAD=/x.so"}, "", []string{"mkdir", root, "home"}},
		{"a relative parent", nil, "", []string{"mkdir", "root", "home"}},
		{"a path with parent steps", nil, "", []string{"mkdir", root + "/../x", "home"}},
		{"an unclean path", nil, "", []string{"mkdir", root + "//", "home"}},
		{"a name outside the allowlist", nil, "", []string{"mkdir", root, "etc"}},
		{"a name with a slash", nil, "", []string{"mkdir", root, "a/b"}},
		{"the index 10000", nil, "", []string{"mkdir", root, "s-10000"}},
		{"a leading zero in the index", nil, "", []string{"mkdir", root, "s-01"}},
		{"profile outside a step directory", nil, "", []string{"mkdir", root, "profile"}},
		{"an upper case name", nil, "", []string{"mkdir", root, "Home"}},
		{"a dot name", nil, "", []string{"mkdir", root, ".x"}},
		{"a name of 64 characters", nil, "", []string{"mkdir", root, strings.Repeat("a", 64)}},
		{"a second operation", nil, "", []string{"mkdir", root, "home", "mkdir", root, "tmp"}},
		{"group 0", nil, "", []string{"group", "0", "KILL"}},
		{"group 1", nil, "", []string{"group", "1", "KILL"}},
		{"group -1", nil, "", []string{"group", "-1", "KILL"}},
		{"a leading zero in the group", nil, "", []string{"group", "077", "KILL"}},
		{"a signal TERM", nil, "", []string{"group", "77", "TERM"}},
		{"a signal 9", nil, "", []string{"group", "77", "9"}},
		{"a group with a letter", nil, "", []string{"group", "077x", "KILL"}},
		{"a long group", nil, "", []string{"group", strings.Repeat("9", 4096), "KILL"}},
		{"read with parent steps", nil, "", []string{"read", root, "../x"}},
		{"read with an absolute dir", nil, "", []string{"read", root, "/etc"}},
		{"read of a link out of the checkout", nil, "", []string{"read", root, "link"}},
		{"read of a file", nil, "", []string{"read", root, "file"}},
		{"write with a bad file name", nil, "x", []string{"write", sdir, "profile", "Token"}},
		{"write with a dot name", nil, "x", []string{"write", sdir, "profile", ".x"}},
		{"write with a name of 64 characters", nil, "x", []string{"write", sdir, "profile", strings.Repeat("a", 64)}},
		{"write with two dots", nil, "x", []string{"write", sdir, "profile", "a..b"}},
		{"write with a slash", nil, "x", []string{"write", sdir, "profile", "a/b"}},
		{"write outside a step directory", nil, "x", []string{"write", root, "profile", "ok"}},
		{"write to another directory name", nil, "x", []string{"write", sdir, "home", "ok"}},
		{"write of 65537 bytes", nil, big, []string{"write", sdir, "profile", "big"}},
		{"write of another file in the step directory", nil, "x", []string{"write", sdir, ".", "helper.sock"}},
		{"write of the configuration in the profile parent", nil, "x", []string{"write", root, ".", "tofu.tfrc"}},
		{"write of the run variables in the profile", nil, "x", []string{"write", root, ".", "run.tfvars"}},
		{"write of another file of variables", nil, "x", []string{"write", sdir, ".", "b.auto.tfvars"}},
		{"write of a path as the configuration", nil, "x", []string{"write", sdir, ".", "../tofu.tfrc"}},
		{"link in a directory that is not the home", nil, "", []string{"link", sdir}},
		{"link in a relative home", nil, "", []string{"link", "home"}},
		{"link in an unclean home", nil, "", []string{"link", sdir + "/../home"}},
		{"link with a second argument", nil, "", []string{"link", root + "/home", "/bin/sh"}},
		{"link with no home", nil, "", []string{"link"}},
		{"link in a missing home", nil, "", []string{"link", root + "/home"}},
		{"write of another file in the Pulumi home", nil, "x", []string{"write", sdir, "pulumi-home", "config.json"}},
		{"Pulumi home outside a step directory", nil, "", []string{"mkdir", root, "pulumi-home"}},
		{"check outside a step directory", nil, "", []string{"check", root, "profile"}},
		{"check of the step directory", nil, "", []string{"check", sdir, "."}},
		{"check of a file name that a write refuses", nil, "", []string{"check", sdir, "profile", "../profile/ok"}},
		{"check of a missing directory", nil, "", []string{"check", sdir, "pulumi-home"}},
		{"check with no directory", nil, "", []string{"check", sdir}},
		{"plugins outside a step directory", nil, "", []string{"plugins", root, root + "/home"}},
		{"plugins of a directory that is not the home", nil, "", []string{"plugins", sdir, root}},
		{"plugins of an unclean home", nil, "", []string{"plugins", sdir, root + "/x/../home"}},
		{"remove of a name outside the allowlist", nil, "", []string{"remove", root, "etc"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assertRefused(t, root, tt.env, tt.stdin, tt.args)
		})
	}
}

// TestStepChildMkdir checks the happy path of mkdir: a directory with mode
// 0700 and the umask 0077, and a refusal of an entry that exists, also a link,
// which keeps its mode.
func TestStepChildMkdir(t *testing.T) {
	t.Parallel()

	root := tree(t)
	f := new(fake)

	if r := call(f, nil, "", "mkdir", root, "home"); r.code != 0 {
		t.Fatalf("mkdir exit %d: %s", r.code, r.stderr)
	}

	info, err := os.Lstat(filepath.Join(root, "home"))
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("home = %v, %v, want a directory with mode 0700", info, err)
	}

	if f.hardened != 1 || len(f.umasks) == 0 || f.umasks[0] != 0o077 {
		t.Fatalf("hardened %d, umasks %v, want one hardening and the umask 0077", f.hardened, f.umasks)
	}
}

// TestStepChildMkdirRefusesAnEntry checks that mkdir refuses an entry that
// exists, a directory with another mode and a link, and that each keeps its
// mode.
func TestStepChildMkdirRefusesAnEntry(t *testing.T) {
	t.Parallel()

	root := tree(t)
	outside := outsideOf(root)

	if err := os.Mkdir(filepath.Join(root, "home"), 0o500); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := os.Symlink(outside, filepath.Join(root, "tmp")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	for _, name := range []string{"home", "tmp"} {
		if code := exitCode(new(fake), "", "mkdir", root, name); code != 1 {
			t.Fatalf("mkdir over %s exit %d, want 1", name, code)
		}
	}

	info, err := os.Lstat(filepath.Join(root, "home"))
	if err != nil || info.Mode().Perm() != 0o500 {
		t.Fatalf("home after a refusal = %v, %v, want the mode 0500 kept", info, err)
	}

	if info, err = os.Lstat(outside); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("the target of the link = %v, %v, want it unchanged", info, err)
	}
}

// TestStepChildWrite checks that a write of 65536 bytes works with mode 0600,
// that it never replaces a file, and that it never writes through a link.
func TestStepChildWrite(t *testing.T) {
	t.Parallel()

	root := tree(t)
	outside := outsideOf(root)
	sdir := filepath.Join(root, "s-0")
	content := strings.Repeat("a", stepchild.MaxWriteBytes)

	name := strings.Repeat("n", stepchild.MaxFileName)

	if r := call(new(fake), nil, content, "write", sdir, "profile", name); r.code != 0 {
		t.Fatalf("write exit %d: %s", r.code, r.stderr)
	}

	path := filepath.Join(sdir, "profile", strings.Repeat("n", stepchild.MaxFileName))

	info, err := os.Lstat(path)
	if err != nil || info.Mode().Perm() != 0o600 || info.Size() != stepchild.MaxWriteBytes {
		t.Fatalf("file = %v, %v, want mode 0600 and 65536 bytes", info, err)
	}

	if code := exitCode(new(fake), "other", "write", sdir, "profile", name); code != 1 {
		t.Fatalf("a second write exit %d, want 1: the file exists", code)
	}

	target := filepath.Join(outside, "secret")
	if err = os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	if err = os.Symlink(target, filepath.Join(sdir, "profile", "linked")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	if code := exitCode(new(fake), "evil", "write", sdir, "profile", "linked"); code != 1 {
		t.Fatalf("a write at a link exit %d, want 1", code)
	}

	if got, rerr := os.ReadFile(filepath.Clean(target)); rerr != nil || string(got) != "keep" {
		t.Fatalf("the file behind the link = %q, want it unchanged", got)
	}
}

// TestStepChildWriteConfig checks the write of the OpenTofu configuration in
// the directory of the step, and that a write never goes through a link there.
func TestStepChildWriteConfig(t *testing.T) {
	t.Parallel()

	root := tree(t)
	sdir := filepath.Join(root, "s-0")
	path := filepath.Join(sdir, "tofu.tfrc")

	if r := call(new(fake), nil, "text", "write", sdir, ".", "tofu.tfrc"); r.code != 0 {
		t.Fatalf("write exit %d: %s", r.code, r.stderr)
	}

	if info, err := os.Lstat(path); err != nil || info.Mode() != 0o600 {
		t.Fatalf("tofu.tfrc = %v, %v, want a regular file with mode 0600", info, err)
	}

	if err := os.Remove(path); err != nil {
		t.Fatalf("remove: %v", err)
	}

	target := filepath.Join(outsideOf(root), "tofu.tfrc")
	if err := os.Symlink(target, path); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	if code := exitCode(new(fake), "text", "write", sdir, ".", "tofu.tfrc"); code != 1 {
		t.Fatalf("a write at a link exit %d, want 1", code)
	}

	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the target of the link = %v, want no file", err)
	}
}

// TestStepChildWriteChecksTheOwner checks that a write in the step directory of
// another user than the child is refused before it makes a file.
//
// Removal test: remove the check of the owner from openOwned.
func TestStepChildWriteChecksTheOwner(t *testing.T) {
	t.Parallel()

	sdir := filepath.Join(tree(t), "s-0")
	sys := new(fake).system()
	sys.Euid = func() int { return os.Geteuid() + 1 }

	var errOut bytes.Buffer

	code := stepchild.Main([]string{"write", sdir, ".", "tofu.tfrc"}, &errOut, &stepchild.IO{
		Stdin: strings.NewReader("secret"), Stdout: &bytes.Buffer{}, Environ: nil, Sys: sys, Files: nil,
	})
	if code != 1 || !strings.Contains(errOut.String(), stepchild.ErrOwner.Error()) {
		t.Fatalf("exit %d, %q, want 1 and ErrOwner", code, errOut.String())
	}

	if info, err := os.Lstat(filepath.Join(sdir, "tofu.tfrc")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused file = %v, %v, want no file", info, err)
	}
}

// TestStepChildWriteChecksTheNewFile checks that a write puts no content in a new
// file of another user.
//
// Removal test: remove the call of checkNewFile from doWrite.
func TestStepChildWriteChecksTheNewFile(t *testing.T) {
	t.Parallel()

	sdir := filepath.Join(tree(t), "s-0")
	path := filepath.Join(sdir, "tofu.tfrc")

	// The check of the directory passes. The user changes when the file exists.
	sys := new(fake).system()
	sys.Euid = func() int {
		if _, err := os.Lstat(path); err == nil {
			return os.Geteuid() + 1
		}

		return os.Geteuid()
	}

	var errOut bytes.Buffer

	code := stepchild.Main([]string{"write", sdir, ".", "tofu.tfrc"}, &errOut, &stepchild.IO{
		Stdin: strings.NewReader("secret"), Stdout: &bytes.Buffer{}, Environ: nil, Sys: sys, Files: nil,
	})
	if code != 1 || !strings.Contains(errOut.String(), stepchild.ErrFile.Error()) {
		t.Fatalf("exit %d, %q, want 1 and ErrFile", code, errOut.String())
	}

	if info, err := os.Lstat(path); err != nil || info.Size() != 0 {
		t.Fatalf("the refused file = %v, %v, want no content", info, err)
	}
}

// TestStepChildRefusesALinkedStepDirectory checks that a check and a link of the
// plugins refuse a step directory that a step moved and replaced with a link.
//
// Removal test: open the directory with openRoot in doCheck, or the step
// directory in LinkPluginCache.
func TestStepChildRefusesALinkedStepDirectory(t *testing.T) {
	t.Parallel()

	root := pulumiTree(t)
	sdir, home := filepath.Join(root, "s-0"), filepath.Join(root, "home")
	moved := filepath.Join(root, "moved")

	if r := call(new(fake), nil, "", "check", sdir, "pulumi-home"); r.code != 0 {
		t.Fatalf("check before the move = %d %s, want 0", r.code, r.stderr)
	}

	if err := errors.Join(os.Rename(sdir, moved), os.Symlink(moved, sdir)); err != nil {
		t.Fatalf("move: %v", err)
	}

	if r := call(new(fake), nil, "", "check", sdir, "pulumi-home"); r.code != 1 {
		t.Errorf("check = %d, want 1", r.code)
	}

	if r := call(new(fake), nil, "", "plugins", sdir, home); r.code != 1 {
		t.Errorf("plugins = %d, want 1", r.code)
	}

	if _, err := os.Lstat(filepath.Join(moved, "pulumi-home", "plugins")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the link in the moved directory = %v, want none", err)
	}
}

// TestStepChildRemoveReadGroup checks the other operations.
func TestStepChildRemoveReadGroup(t *testing.T) {
	t.Parallel()

	root := tree(t)

	if r := call(new(fake), nil, "", "read", root, "s-0"); r.code != 0 || r.out != "s-0" {
		t.Fatalf("read exit %d, output %q, want 0 and s-0", r.code, r.out)
	}

	if r := call(new(fake), nil, "", "remove", root, "s-0"); r.code != 0 {
		t.Fatalf("remove exit %d: %s", r.code, r.stderr)
	}

	if _, err := os.Lstat(filepath.Join(root, "s-0")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("s-0 after the remove = %v, want it gone", err)
	}

	// The launcher asks only for a directory that it made.
	if r := call(new(fake), nil, "", "remove", root, "s-0"); r.code != 1 {
		t.Fatalf("remove of a missing directory exit %d, want 1", r.code)
	}

	f := new(fake)
	if code := exitCode(f, "", "group", "4242", "INT"); code != 0 || len(f.kills) != 1 ||
		f.kills[0] != "-4242 interrupt" {
		t.Fatalf("group INT exit %d, kills %v, want one kill of -4242", code, f.kills)
	}

	// ESRCH is success: no process of the group is left.
	g := &fake{unpacker: nil, hardened: 0, umasks: nil, kills: nil, killErr: syscall.ESRCH, files: nil}
	if code := exitCode(g, "", "group", "4242", "KILL"); code != 0 {
		t.Fatalf("group KILL with ESRCH exit %d, want 0", code)
	}

	h := &fake{unpacker: nil, hardened: 0, umasks: nil, kills: nil, killErr: syscall.EPERM, files: nil}
	if code := exitCode(h, "", "group", "4242", "KILL"); code != 1 {
		t.Fatalf("group KILL with EPERM exit %d, want 1", code)
	}
}

// TestStepChildHardensFirst checks that the child sets no_new_privs and not
// dumpable before any other call, and refuses to go on when that fails.
func TestStepChildHardensFirst(t *testing.T) {
	t.Parallel()

	var order []string

	sys := stepchild.System{
		Harden: func() error { order = append(order, "harden"); return syscall.EPERM },
		Umask:  func(int) int { order = append(order, "umask"); return 0 },
		Kill:   func(int, syscall.Signal) error { order = append(order, "kill"); return nil },
		Euid:   os.Geteuid,
		File:   nil,
	}

	var errOut bytes.Buffer

	code := stepchild.Main([]string{"group", "4242", "KILL"}, &errOut, &stepchild.IO{
		Stdin: strings.NewReader(""), Stdout: new(bytes.Buffer), Environ: nil, Sys: sys, Files: nil,
	})
	if code != 1 || strings.Join(order, ",") != "harden" {
		t.Fatalf("exit %d, calls %v, want exit 1 and the hardening only", code, order)
	}
}

// assertRefused runs the child and checks that it refuses: exit code 1, one
// line on standard error, no output, no kill and no change of the tree.
func assertRefused(t *testing.T, root string, env []string, stdin string, args []string) {
	t.Helper()

	before := entries(t, root)
	f := new(fake)

	r := call(f, env, stdin, args...)
	if r.code != 1 || r.out != "" {
		t.Fatalf("exit %d, stdout %q, want exit 1 and no output", r.code, r.out)
	}

	if strings.Count(r.stderr, "\n") != 1 || !strings.HasSuffix(r.stderr, "\n") {
		t.Fatalf("stderr = %q, want one line", r.stderr)
	}

	if after := entries(t, root); after != before {
		t.Fatalf("the tree changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}

	if len(f.kills) != 0 {
		t.Fatalf("kills = %v, want none", f.kills)
	}
}

// errControl is an error text with CR, LF and other control characters.
var errControl = errors.New("x\r\ny\x01z\x7fw")

// TestMainAnswersOneLine gives the child a signal that fails with an error text
// that holds CR, LF and other control characters. The answer on standard error
// is one line, with a '?' in place of each control character.
//
// Removal test: remove the oneLine call of Main, and the answer has two lines.
func TestMainAnswersOneLine(t *testing.T) {
	t.Parallel()

	f := &fake{unpacker: nil, hardened: 0, umasks: nil, kills: nil, killErr: errControl, files: nil}

	r := call(f, nil, "", "group", "1234", "KILL")
	if r.code != 1 {
		t.Fatalf("exit %d, want 1; stderr %q", r.code, r.stderr)
	}

	if strings.Count(r.stderr, "\n") != 1 || !strings.HasSuffix(r.stderr, "\n") {
		t.Fatalf("stderr = %q, want one line", r.stderr)
	}

	if strings.ContainsAny(strings.TrimSuffix(r.stderr, "\n"), "\r\n\x01\x7f") {
		t.Fatalf("stderr = %q, want no control character", r.stderr)
	}

	if !strings.Contains(r.stderr, "x??y?z?w") {
		t.Fatalf("stderr = %q, want the control characters as '?'", r.stderr)
	}
}
