package stepchild

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// ErrEntry reports an entry of a step with another type, owner, group or mode.
var ErrEntry = errors.New("the entry of the step has another type, owner, group or mode")

// parseCheck checks the arguments of check: the directory of a step, a
// directory in it, and for a file the name of the file.
func parseCheck(args []string) (op, error) {
	const (
		dirArgs  = 3
		fileArgs = 4
	)

	if len(args) < dirArgs || !cleanAbs(args[1]) || !stepDirIndex(filepath.Base(args[1])) {
		return op{}, errCheckArgs()
	}

	o := newOp(opCheck, args[1], args[2])

	switch {
	case len(args) == dirArgs && (args[2] == nameProfile || args[2] == namePulumiHome):
		return o, nil
	case len(args) == fileArgs && writeTarget(args[2], args[3]):
		o.sub = args[3]

		return o, nil
	default:
		return op{}, errCheckArgs()
	}
}

func errCheckArgs() error {
	return fmt.Errorf("%w: check takes a step directory, a directory in it, and a file name of a write", ErrArgs)
}

// doCheck checks an entry that an earlier child made: a directory with mode
// 0700 or a regular file with mode 0600, and the user and the group of the
// child as owner. The launcher cannot look into the directory of the step
// user, so it asks a second child.
//
// Defense in depth: the child that makes an entry checks it too; this check
// stays so that a swap between the two children cannot give the step an entry
// of another user or another type.
func doCheck(o *op, in *IO) error {
	root, err := openOwned(o.dir, in.Sys.Euid())
	if err != nil {
		return err
	}

	path, want := o.name, fs.ModeDir|ownDirMode
	if o.sub != "" {
		path, want = filepath.Join(o.name, o.sub), ownFileMode
	}

	return closeRoot(root, checkEntry(root, path, want, in))
}

// checkEntry checks the entry path in root against the type and the mode want.
// It looks at the entry itself first, because an open of root follows a link
// that stays in root, and an open of a FIFO can block.
func checkEntry(root *os.Root, path string, want fs.FileMode, in *IO) error {
	info, err := root.Lstat(path)
	if err != nil {
		return fmt.Errorf("stat the entry: %w", err)
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || info.Mode() != want || int(st.Uid) != in.Sys.Euid() || int(st.Gid) != os.Getegid() {
		return ErrEntry
	}

	return nil
}
