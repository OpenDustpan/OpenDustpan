// Package stepchild is the short-lived child of the launcher that does each
// action as the step user: it makes and removes the directories of a step,
// writes, checks and opens a file, links the plugins, binds the helper socket,
// reads the step directory and signals a process group. The
// launcher keeps only CAP_SETUID and CAP_SETGID, so it cannot do these
// actions for a file or a process of another user. It starts this child with
// the credential of the step user, and the child does one action.
//
// The child trusts nothing. It checks its argument list against an allowlist,
// refuses a non-empty environment, and reaches each path through an os.Root
// of its directory.
package stepchild

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Name is the base name of the program under which the launcher starts the
// child. launcher.Parse selects the mode by it.
const Name = "dustpan-step-child"

// Limits of the child.
const (
	// MaxWriteBytes is the largest content of a write.
	MaxWriteBytes = 64 << 10
	// MaxStepIndex is the largest index of the directory of a step.
	MaxStepIndex = 9999
	// MaxFileName is the longest file name of a write.
	MaxFileName = 63
	// MaxRun is the time after which the program of the child ends itself. The
	// launcher waits as long, and then fails closed.
	MaxRun = 5 * time.Second
)

// The operations of the child.
const (
	opMkdir    = "mkdir"
	opWrite    = "write"
	opRemove   = "remove"
	opRead     = "read"
	opGroup    = "group"
	opBind     = "bind"
	opOpen     = "open"
	opCreate   = "create"
	opLink     = "link"
	opCheckout = "checkout"
	opFiles    = "files"
	opCheck    = "check"
	opCache    = "plugins"
)

// The names that a directory operation accepts.
const (
	nameCheckout = "checkout"
	nameHome     = "home"
	nameTmp      = "tmp"
	nameProfile  = "profile"
	// nameStepDir names the directory of the step itself in a write.
	nameStepDir = "."
	// namePulumiHome is the Pulumi home directory of a step.
	namePulumiHome = "pulumi-home"
)

// These and fileRunVariables are the only files that a write makes in the directory of the step itself.
const (
	// fileOpenTofuConfig is the OpenTofu CLI configuration.
	fileOpenTofuConfig = "tofu.tfrc"
	// fileProfileValues holds the values of the profiles for OpenTofu.
	fileProfileValues = "profile.tfvars.json"
)

// fileRunVariables is the file of the run variables of a plan step.
const fileRunVariables = "run.tfvars"

// filePulumiCredentials is the only file that a write makes in the Pulumi home
// directory of a step.
const filePulumiCredentials = "credentials.json"

// Errors of the child. Each one is the one line on its standard error.
var (
	// ErrArgs reports an argument list that is not on the allowlist.
	ErrArgs = errors.New("the argument list is not valid")
	// ErrEnvironment reports a non-empty environment.
	ErrEnvironment = errors.New("the environment is not empty")
	// ErrHarden reports a failed set of no_new_privs or of not dumpable.
	ErrHarden = errors.New("the child could not harden itself")
	// ErrOwner reports a new directory with another owner or another mode.
	ErrOwner = errors.New("the new directory has another owner or another mode")
	// ErrFile reports a new file with another type, owner or mode.
	ErrFile = errors.New("the new file has another type, owner or mode")
	// ErrTooLarge reports content above MaxWriteBytes.
	ErrTooLarge = errors.New("the content is too large")
	// ErrNotDirectory reports a step directory that is not a directory.
	ErrNotDirectory = errors.New("the path is not a directory")
)

// System holds the calls of the child that a test replaces. It is a struct of
// functions.
type System struct {
	// Harden sets no_new_privs and not dumpable.
	Harden func() error
	// Umask sets the file mode creation mask.
	Umask func(mask int) int
	// Kill sends a signal.
	Kill func(pid int, sig syscall.Signal) error
	// Euid returns the effective user ID.
	Euid func() int
	// File returns the open file of an inherited descriptor.
	File func(fd uintptr, name string) *os.File
}

// IO holds the standard streams and the environment of the child.
type IO struct {
	Stdin   io.Reader
	Stdout  io.Writer
	Environ []string
	Sys     System
	// Files unpacks a file set. With nil, the operation files is refused.
	Files FileSetUnpacker
}

// Main runs one operation of args, the arguments after the program name. It
// returns 0 on success, and 1 after one line on stderr.
func Main(args []string, stderr io.Writer, in *IO) int {
	if err := run(args, in); err != nil {
		// A line of the error only: no path of the step and no content.
		if _, werr := fmt.Fprintln(stderr, "dustpan-step-child: "+oneLine(err.Error())); werr != nil {
			return 1
		}

		return 1
	}

	return 0
}

// oneLine returns s with each control character replaced, so that the answer
// is one line.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return '?'
		}

		return r
	}, s)
}

// op is one checked operation.
type op struct {
	kind string
	// dir is the absolute clean directory of the operation: the parent, the
	// step directory or the checkout.
	dir string
	// name is the entry name, the file name or the relative directory.
	name string
	// sub is the second name of a write: the file name.
	sub string
	// pgid and sig are for a group operation.
	pgid int
	sig  syscall.Signal
}

// stepUmask is the umask of every file and directory that the child makes: the
// owner only.
const stepUmask = 0o077

// newOp returns an operation of kind with the directory and the name.
func newOp(kind, dir, name string) op {
	return op{kind: kind, dir: dir, name: name, sub: "", pgid: 0, sig: 0}
}

// run checks the environment and the argument list, hardens the child, and
// does the operation.
func run(args []string, in *IO) error {
	// Defense in depth: the launcher starts the child with an empty
	// environment; this check stays so that a changed start path cannot give
	// the child a variable such as LD_PRELOAD.
	if len(in.Environ) != 0 {
		return ErrEnvironment
	}

	o, err := parse(args)
	if err != nil {
		return err
	}

	if err = in.Sys.Harden(); err != nil {
		return fmt.Errorf("%w: %w", ErrHarden, err)
	}

	return operations()[o.kind].do(&o, in)
}

// operation is one kind of operation of the child.
type operation struct {
	// parse checks the arguments. The op that it returns has the kind args[0].
	parse func(args []string) (op, error)
	do    func(o *op, in *IO) error
}

// operations returns each kind of operation. parse and run both read this table,
// so no accepted kind is without an action.
func operations() map[string]operation {
	return map[string]operation{
		opMkdir:    {parse: parseMkdir, do: doMkdir},
		opWrite:    {parse: parseWrite, do: doWrite},
		opRemove:   {parse: parseRemove, do: func(o *op, _ *IO) error { return doRemove(o) }},
		opRead:     {parse: parseRead, do: doRead},
		opGroup:    {parse: parseGroup, do: doGroup},
		opBind:     {parse: parseBind, do: doBind},
		opOpen:     {parse: parseFile, do: doFile},
		opCreate:   {parse: parseFile, do: doFile},
		opLink:     {parse: parseLink, do: doLink},
		opCheck:    {parse: parseCheck, do: doCheck},
		opCache:    {parse: parsePluginCache, do: doPluginCache},
		opCheckout: {parse: parseCheckout, do: func(_ *op, in *IO) error { return doCheckout(in) }},
		opFiles:    {parse: parseFiles, do: func(_ *op, in *IO) error { return doFiles(in) }},
	}
}

var (
	stepDirRe  = regexp.MustCompile(`^s-(0|[1-9]\d{0,3})$`)
	fileNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)
)

// parse checks an argument list against the allowlist. It refuses anything
// else; it never repairs a value.
func parse(args []string) (op, error) {
	if len(args) == 0 {
		return op{}, fmt.Errorf("%w: no operation", ErrArgs)
	}

	known, ok := operations()[args[0]]
	if !ok {
		return op{}, fmt.Errorf("%w: unknown operation", ErrArgs)
	}

	return known.parse(args)
}

// cleanAbs reports whether p is an absolute clean path.
func cleanAbs(p string) bool {
	return p != "" && filepath.IsAbs(p) && filepath.Clean(p) == p && !strings.ContainsRune(p, 0)
}

// stepDirIndex reports whether name is s-<index> with an index from 0 to
// MaxStepIndex and no leading zero.
func stepDirIndex(name string) bool {
	m := stepDirRe.FindStringSubmatch(name)
	if m == nil {
		return false
	}

	n, err := strconv.Atoi(m[1])

	return err == nil && n <= MaxStepIndex
}

// dirName reports whether name is a name that a directory operation accepts
// below dir.
func dirName(dir, name string) bool {
	switch name {
	case nameCheckout, nameHome, nameTmp, StagingName:
		return true
	case nameProfile, namePulumiHome:
		// These directories are in the directory of a step.
		return stepDirIndex(filepath.Base(dir))
	default:
		return stepDirIndex(name)
	}
}

func parseMkdir(args []string) (op, error) {
	if len(args) != 3 || !cleanAbs(args[1]) || !dirName(args[1], args[2]) {
		return op{}, fmt.Errorf("%w: mkdir takes a clean absolute directory and an allowed name", ErrArgs)
	}

	return newOp(opMkdir, args[1], args[2]), nil
}

func parseRemove(args []string) (op, error) {
	if len(args) != 3 || !cleanAbs(args[1]) || !dirName(args[1], args[2]) {
		return op{}, fmt.Errorf("%w: remove takes a clean absolute directory and an allowed name", ErrArgs)
	}

	return newOp(opRemove, args[1], args[2]), nil
}

func parseWrite(args []string) (op, error) {
	const argc = 4

	if len(args) != argc || !cleanAbs(args[1]) || !stepDirIndex(filepath.Base(args[1])) ||
		!writeTarget(args[2], args[3]) {
		return op{}, fmt.Errorf(
			"%w: write takes a step directory, profile and a file name, . and %s, %s or %s, or %s and %s",
			ErrArgs,
			fileOpenTofuConfig,
			fileRunVariables,
			fileProfileValues,
			namePulumiHome,
			filePulumiCredentials,
		)
	}

	o := newOp(opWrite, args[1], args[2])
	o.sub = args[3]

	return o, nil
}

// writeTarget reports whether a write accepts the file name in the directory
// dir of a step: a file name of the allowlist in profile, only the OpenTofu
// configuration, profile values and run variables in the directory of the step itself, and
// only the credentials file in the Pulumi home directory.
func writeTarget(dir, name string) bool {
	switch dir {
	case nameProfile:
		return fileNameRe.MatchString(name) && !strings.Contains(name, "..")
	case nameStepDir:
		return name == fileOpenTofuConfig || name == fileRunVariables || name == fileProfileValues
	case namePulumiHome:
		return name == filePulumiCredentials
	default:
		return false
	}
}

func parseRead(args []string) (op, error) {
	if len(args) != 3 || !cleanAbs(args[1]) || !filepath.IsLocal(args[2]) {
		return op{}, fmt.Errorf("%w: read takes a clean absolute checkout and a local path", ErrArgs)
	}

	return newOp(opRead, args[1], args[2]), nil
}

func parseGroup(args []string) (op, error) {
	const argc = 3

	if len(args) != argc {
		return op{}, fmt.Errorf("%w: group takes a group and a signal", ErrArgs)
	}

	pgid, ok := groupNumber(args[1])
	if !ok {
		return op{}, fmt.Errorf("%w: the group is not a decimal number above 1", ErrArgs)
	}

	var sig syscall.Signal

	switch args[2] {
	case "INT":
		sig = syscall.SIGINT
	case "KILL":
		sig = syscall.SIGKILL
	default:
		return op{}, fmt.Errorf("%w: the signal is INT or KILL", ErrArgs)
	}

	o := newOp(opGroup, "", "")
	o.pgid, o.sig = pgid, sig

	return o, nil
}

// maxGroupDigits is the longest decimal text of a group number.
const maxGroupDigits = 10

// groupNumber parses a decimal group number above 1 with no sign and no
// leading zero.
func groupNumber(text string) (int, bool) {
	if text == "" || len(text) > maxGroupDigits || (len(text) > 1 && text[0] == '0') {
		return 0, false
	}

	for _, r := range text {
		if r < '0' || r > '9' {
			return 0, false
		}
	}

	pgid, err := strconv.Atoi(text)
	// Defense in depth: group 0, 1 and negative numbers address the caller, the
	// init process or every process; the text check above refuses a sign, and
	// this check refuses the numbers 0 and 1.
	if err != nil || pgid <= 1 {
		return 0, false
	}

	return pgid, true
}

// openRoot opens dir as an os.Root.
func openRoot(dir string) (*os.Root, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open the directory: %w", err)
	}

	return root, nil
}

// openOwned opens dir as an os.Root and refuses a link at dir and a directory of
// a user other than uid. A step could move its home or the directory of a step
// and leave a link: os.OpenRoot would follow it, and the child would work in
// another place.
func openOwned(dir string, uid int) (*os.Root, error) {
	f, err := os.OpenFile(filepath.Clean(dir), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("open the directory: %w", err)
	}

	info, err := f.Stat()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("stat the directory: %w", err), f.Close())
	}

	if err = f.Close(); err != nil {
		return nil, fmt.Errorf("close the directory: %w", err)
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != uid {
		return nil, ErrOwner
	}

	return openSame(dir, info)
}

// openSame opens dir as an os.Root and refuses each directory but want. The open
// follows a link that came after the caller looked at dir.
func openSame(dir string, want fs.FileInfo) (*os.Root, error) {
	root, err := openRoot(dir)
	if err != nil {
		return nil, err
	}

	same, err := root.Stat(".")
	if err != nil || !os.SameFile(want, same) {
		return nil, closeRoot(root, errors.Join(ErrOwner, err))
	}

	return root, nil
}

// closeRoot closes root and joins its error to err.
func closeRoot(root *os.Root, err error) error {
	if cerr := root.Close(); cerr != nil {
		return errors.Join(err, fmt.Errorf("close the directory: %w", cerr))
	}

	return err
}

// ownDirMode is the mode of a directory that the child makes.
const ownDirMode = 0o700

// doMkdir makes the directory with umask 0077 and mode 0700. It refuses an
// entry that exists, also a link, so no existing directory gets a new mode.
// The parent opens with no read permission, because the step root has none.
func doMkdir(o *op, in *IO) error {
	parent, closeParent, err := openParent(o.dir)
	if err != nil {
		return err
	}

	in.Sys.Umask(stepUmask)

	target := filepath.Join(parent, o.name)

	err = syscall.Mkdir(target, ownDirMode)
	if err != nil {
		err = fmt.Errorf("make the directory: %w", err)
	} else {
		err = checkNewDir(target, in)
	}

	return joinClose(err, closeParent)
}

// joinClose runs closeFn and adds its error to err.
func joinClose(err error, closeFn func() error) error {
	if cerr := closeFn(); cerr != nil {
		return errors.Join(err, cerr)
	}

	return err
}

// checkNewDir checks the new directory through its descriptor: a directory
// with mode 0700 and the user of the child as owner. The open does not follow a
// link.
func checkNewDir(path string, in *IO) error {
	f, err := os.OpenFile(filepath.Clean(path), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("open the new directory: %w", err)
	}

	info, statErr := f.Stat()
	closeErr := f.Close()

	if statErr != nil {
		return fmt.Errorf("stat the new directory: %w", statErr)
	}

	if closeErr != nil {
		return fmt.Errorf("close the new directory: %w", closeErr)
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm() != ownDirMode ||
		info.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 ||
		int(st.Uid) != in.Sys.Euid() {
		return ErrOwner
	}

	return nil
}

// ownFileMode is the mode of a file that the child writes.
const ownFileMode = 0o600

// doWrite writes the content of standard input to a new file in the profile
// directory or in the directory of a step. The file must not exist. It checks
// the type, the mode and the owner of the new file through its descriptor: the
// launcher has no permission to look into the directory of the step user.
func doWrite(o *op, in *IO) error {
	content, err := io.ReadAll(io.LimitReader(in.Stdin, MaxWriteBytes+1))
	if err != nil {
		return fmt.Errorf("read the content: %w", err)
	}

	if len(content) > MaxWriteBytes {
		return ErrTooLarge
	}

	root, err := openOwned(o.dir, in.Sys.Euid())
	if err != nil {
		return err
	}

	in.Sys.Umask(stepUmask)

	// A link at o.name cannot leave root.
	path := filepath.Join(o.name, o.sub)

	f, err := root.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, ownFileMode)
	if err != nil {
		return closeRoot(root, fmt.Errorf("create the file: %w", err))
	}

	if err = checkNewFile(f, in); err == nil {
		_, err = f.Write(content)
	}

	if cerr := f.Close(); cerr != nil {
		err = errors.Join(err, cerr)
	}

	if err != nil {
		return closeRoot(root, fmt.Errorf("write the file: %w", err))
	}

	return closeRoot(root, nil)
}

// checkNewFile checks the open new file f before it gets content: a regular
// file with mode 0600 and the user of the child as owner.
func checkNewFile(f *os.File, in *IO) error {
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat the new file: %w", err)
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm() != ownFileMode || int(st.Uid) != in.Sys.Euid() {
		return ErrFile
	}

	return nil
}

// doRemove removes the entry and what it holds. A directory is emptied through
// an os.Root of itself, and its entry is removed through the open parent, which
// needs no read permission. A link or a file at the name is unlinked and not
// followed. A missing entry is an error: the launcher asks only for a directory
// that it made, and a step that moved it has its files in another place.
//
// Defense in depth: the launcher compares the directory with the one that it made
// before it starts this child. The error here does not rely on it.
func doRemove(o *op) error {
	parent, closeParent, err := openParent(o.dir)
	if err != nil {
		return err
	}

	return joinClose(removeEntry(filepath.Join(parent, o.name)), closeParent)
}

// removeEntry removes the entry at path, with no following of a link.
func removeEntry(path string) error {
	f, err := os.OpenFile(filepath.Clean(path), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrPermission) {
		f, err = openLocked(path)
	}

	if err != nil {
		// Not a directory, or a link, or missing: unlink it.
		if uerr := syscall.Unlink(path); uerr != nil {
			return fmt.Errorf("remove the entry: %w", uerr)
		}

		return nil
	}

	err = emptyDir(f)
	if cerr := f.Close(); cerr != nil {
		err = errors.Join(err, cerr)
	}

	if err != nil {
		return err
	}

	if rerr := syscall.Rmdir(path); rerr != nil {
		return fmt.Errorf("remove the directory: %w", rerr)
	}

	return nil
}

// openLocked gives the directory at path the mode 0700 and opens it. A step can
// remove its own permission on a directory, and the credentials in it must go
// all the same. The child has the rights of the step user only, so a link that
// comes between the calls cannot change a mode that the step cannot change.
func openLocked(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("stat the directory: %w", err)
	}

	if !info.IsDir() {
		return nil, ErrNotDirectory
	}

	if err = os.Chmod(path, ownDirMode); err != nil {
		return nil, fmt.Errorf("unlock the directory: %w", err)
	}

	f, err := os.OpenFile(filepath.Clean(path), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("open the directory: %w", err)
	}

	return f, nil
}

// RemoveAll removes name in root. When a directory in it has no permission for
// its owner, it gives each directory the mode 0700 and tries again.
func RemoveAll(root *os.Root, name string) error {
	err := root.RemoveAll(name)
	if err == nil {
		return nil
	}

	if !errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("remove: %w", err)
	}

	werr := fs.WalkDir(root.FS(), name, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}

		return root.Chmod(path, ownDirMode)
	})

	return errors.Join(werr, root.RemoveAll(name))
}

// emptyDir removes each entry of the open directory f, through an os.Root. It
// gives the directory the mode 0700 first, because a step can take its own write
// permission away.
func emptyDir(f *os.File) error {
	if err := f.Chmod(ownDirMode); err != nil {
		return fmt.Errorf("unlock the directory: %w", err)
	}

	names, err := f.Readdirnames(-1)
	if err != nil {
		return fmt.Errorf("list the directory: %w", err)
	}

	root, err := os.OpenRoot("/proc/self/fd/" + strconv.Itoa(int(f.Fd())))
	if err != nil {
		return fmt.Errorf("open the directory: %w", err)
	}

	for _, name := range names {
		if rerr := RemoveAll(root, name); rerr != nil {
			err = errors.Join(err, fmt.Errorf("remove %s: %w", name, rerr))
		}
	}

	return closeRoot(root, err)
}

// doRead checks that dir is a directory in the checkout, and writes its
// name to standard output.
func doRead(o *op, in *IO) error {
	root, err := openRoot(o.dir)
	if err != nil {
		return err
	}

	info, serr := root.Stat(o.name)

	switch {
	case serr != nil:
		err = fmt.Errorf("stat the directory: %w", serr)
	case !info.IsDir():
		err = ErrNotDirectory
	default:
		_, err = io.WriteString(in.Stdout, o.name)
	}

	return closeRoot(root, err)
}

// doGroup sends the signal to the process group. A group with no process left
// is success.
func doGroup(o *op, in *IO) error {
	err := in.Sys.Kill(-o.pgid, o.sig)
	if err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("signal the group: %w", err)
	}

	return nil
}
