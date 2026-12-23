package stepchild

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

// HelperLink is the name under which OpenTofu finds the launcher as its
// credentials helper.
const HelperLink = "terraform-credentials-dustpan"

// The directories in the home of the steps where OpenTofu looks for a
// credentials helper. OpenTofu looks in pluginDir and in the directory of the
// platform in pluginDir, for example linux_amd64. It also looks in the
// directory that XDG_DATA_HOME names: the launcher refuses a tool step that sets
// this variable.
const (
	configDir = ".terraform.d"
	pluginDir = ".terraform.d/plugins"
)

// execAccess is X_OK of access(2).
const execAccess = 1

// writeAccess is W_OK of access(2).
const writeAccess = 2

// Errors of the helper link.
var (
	// ErrPlanted reports a file in the home of the steps that OpenTofu could
	// start in place of the launcher as its credentials helper.
	ErrPlanted = errors.New("another OpenTofu credentials helper with the name dustpan is in the home of the steps")
	// ErrPluginDir reports a plugin directory that is a link or not a directory.
	ErrPluginDir = errors.New("the plugin directory in the home of the steps is not a directory")
	// ErrOpenProgram reports a launcher binary that the step user can replace.
	ErrOpenProgram = errors.New("the step user can replace the launcher binary")
	// ErrHelperProgram reports a launcher binary that the step user cannot run.
	ErrHelperProgram = errors.New("the step user cannot run the launcher binary as the credentials helper")
)

// platformRe matches the name of the plugin directory of a platform. It
// matches each platform, because the OpenTofu of the image can have another
// architecture than the launcher.
var platformRe = regexp.MustCompile(`^[a-z0-9]+_[a-z0-9]+$`)

func parseLink(args []string) (op, error) {
	if len(args) != 2 || !cleanAbs(args[1]) || filepath.Base(args[1]) != nameHome {
		return op{}, fmt.Errorf("%w: link takes the clean absolute home directory of the steps", ErrArgs)
	}

	return newOp(opLink, args[1], HelperLink), nil
}

// doLink links the program of the child, which is the launcher binary, as the
// credentials helper of OpenTofu.
func doLink(o *op, in *IO) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find the launcher binary: %w", err)
	}

	err = checkNotOpen(exe, in.Sys.Euid())
	if err != nil {
		return err
	}

	return LinkHelper(o.dir, exe)
}

// checkNotOpen refuses the program exe when the user uid can replace it: the
// user owns or can write the file or a directory of its path. The link names
// the path, so a replaced file would get the socket of the tool step.
func checkNotOpen(exe string, uid int) error {
	for path := exe; ; path = filepath.Dir(path) {
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrHelperProgram, err)
		}

		if replaceable(info, uid, syscall.Access(path, writeAccess) == nil) {
			return ErrOpenProgram
		}

		if path == filepath.Dir(path) {
			return nil
		}
	}
}

// replaceable reports whether the user uid can replace the file or an entry of
// the directory info. writable tells that the user can write it. A directory
// with the sticky bit is safe: another user cannot rename or remove an entry in
// it. The bit protects no file.
func replaceable(info fs.FileInfo, uid int, writable bool) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	sticky := info.IsDir() && info.Mode()&fs.ModeSticky != 0

	return !ok || int(st.Uid) == uid || (writable && !sticky)
}

// LinkHelper makes the link HelperLink to the program exe in the OpenTofu
// plugin directory of the directory home. Run it as the user of the steps.
//
// The steps of a phase share one home, and OpenTofu prefers a helper with a
// version in its name. So an earlier step could leave a program that gets the
// socket of a later tool step. LinkHelper refuses each such entry with
// ErrPlanted and removes nothing. It also refuses a program that the caller
// cannot run, because OpenTofu gives no error for a helper that it cannot
// find. A link to exe that is there already is accepted.
func LinkHelper(home, exe string) error {
	if err := checkProgram(exe); err != nil {
		return err
	}

	root, err := openOwned(home, os.Geteuid())
	if err != nil {
		return err
	}

	return closeRoot(root, linkIn(root, exe))
}

// checkProgram checks that exe is a regular file that the caller can run.
func checkProgram(exe string) error {
	if !cleanAbs(exe) {
		return fmt.Errorf("%w: its path is not a clean absolute path", ErrHelperProgram)
	}

	info, err := os.Stat(exe)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrHelperProgram, err)
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: it is not a regular file", ErrHelperProgram)
	}

	if err = syscall.Access(exe, execAccess); err != nil {
		return fmt.Errorf("%w: %w", ErrHelperProgram, err)
	}

	return nil
}

// linkIn makes the link in the home root.
func linkIn(root *os.Root, exe string) error {
	for _, dir := range []string{configDir, pluginDir} {
		if err := ensureDir(root, dir); err != nil {
			return err
		}
	}

	linked, err := scanPlugins(root, exe)
	if err != nil || linked {
		return err
	}

	if err = root.Symlink(exe, filepath.Join(pluginDir, HelperLink)); err != nil {
		return fmt.Errorf("link the credentials helper: %w", err)
	}

	return nil
}

// ensureDir makes dir with mode 0700 when it is missing, and refuses an entry
// that is a link or not a directory.
func ensureDir(root *os.Root, dir string) error {
	err := root.Mkdir(dir, ownDirMode)
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("make the plugin directory: %w", err)
	}

	info, err := root.Lstat(dir)
	if err != nil {
		return fmt.Errorf("stat the plugin directory: %w", err)
	}

	if !info.IsDir() {
		return fmt.Errorf("%w: %s", ErrPluginDir, dir)
	}

	return nil
}

// scanPlugins looks at each place where OpenTofu finds a credentials helper.
// It reports whether the link to exe is there, and refuses each other entry
// that OpenTofu could take for the helper.
func scanPlugins(root *os.Root, exe string) (bool, error) {
	entries, err := fs.ReadDir(root.FS(), pluginDir)
	if err != nil {
		return false, fmt.Errorf("list the plugin directory: %w", err)
	}

	linked := false

	for _, e := range entries {
		path := filepath.Join(pluginDir, e.Name())

		switch {
		case e.Name() == HelperLink && linksTo(root, path, exe):
			linked = true
		case isHelperName(e.Name()):
			return false, fmt.Errorf("%w: %q", ErrPlanted, path)
		case platformRe.MatchString(e.Name()):
			if err := scanPlatform(root, path); err != nil {
				return false, err
			}
		default:
			// OpenTofu does not start this entry as the helper dustpan.
		}
	}

	return linked, nil
}

// scanPlatform refuses a helper in the plugin directory of one platform.
func scanPlatform(root *os.Root, dir string) error {
	if err := ensureDir(root, dir); err != nil {
		return err
	}

	entries, err := fs.ReadDir(root.FS(), dir)
	if err != nil {
		return fmt.Errorf("list the plugin directory: %w", err)
	}

	for _, e := range entries {
		if isHelperName(e.Name()) {
			return fmt.Errorf("%w: %q", ErrPlanted, filepath.Join(dir, e.Name()))
		}
	}

	return nil
}

// isHelperName reports whether OpenTofu could read name as the helper dustpan.
// The name can end with a version, for example _v1.0.0.
func isHelperName(name string) bool {
	return strings.HasPrefix(strings.ToLower(name), HelperLink)
}

// linksTo reports whether path is a link with the target exe.
func linksTo(root *os.Root, path, exe string) bool {
	target, err := root.Readlink(path)

	return err == nil && target == exe
}
