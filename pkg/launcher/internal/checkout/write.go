package checkout

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"opendustpan.org/opendustpan/pkg/launcher/internal/gitpack"
)

// The modes of the files and directories. The code sets them with Chmod too,
// so the umask of the process does not change them.
const (
	modeFile       = 0o644
	modeExecutable = 0o755
	modeDirectory  = 0o755
	// modeNew is the mode of a file before it has its content.
	modeNew = 0o600
)

// write makes the directories, then the files, then the links. No link exists
// while a file is written, so no write follows a link of the commit.
//
// Defense in depth: newPlan checked every name and link. This layer does not
// rely on it: os.Root refuses a path outside dir, and each call fails when the
// entry exists. So two names that the file system does not tell apart fail, and
// one never replaces the other.
func (p *plan) write(ctx context.Context, dir *os.Root) error {
	for _, step := range []func(path string, e *entry) error{
		func(path string, e *entry) error { return writeDirectory(dir, path, e) },
		func(path string, e *entry) error { return p.writeFile(dir, path, e) },
		func(path string, e *entry) error { return p.writeLink(dir, path, e) },
	} {
		for i := range p.entries {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("write the files of the commit: %w", err)
			}

			if err := step(p.path(i), &p.entries[i]); err != nil {
				return err
			}
		}
	}

	return nil
}

func writeDirectory(dir *os.Root, path string, e *entry) error {
	if e.kind != kindDirectory && e.kind != kindModule {
		return nil
	}

	if err := dir.Mkdir(path, modeDirectory); err != nil {
		return fileError("make a directory", path, err)
	}

	if err := dir.Chmod(path, modeDirectory); err != nil {
		return fileError("set the mode of a directory", path, err)
	}

	return nil
}

func (p *plan) writeLink(dir *os.Root, path string, e *entry) error {
	if e.kind != kindLink {
		return nil
	}

	target, err := p.content(e.id, gitpack.Blob, maxTarget)
	if err != nil {
		return fileError("read a link", path, err)
	}

	if err = dir.Symlink(string(target), path); err != nil {
		return fileError("make a link", path, err)
	}

	return nil
}

func (p *plan) writeFile(dir *os.Root, path string, e *entry) error {
	if e.kind != kindFile && e.kind != kindExecutable {
		return nil
	}

	mode := os.FileMode(modeFile)
	if e.kind == kindExecutable {
		mode = modeExecutable
	}

	f, err := dir.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, modeNew)
	if err != nil {
		return fileError("make a file", path, err)
	}

	err = p.fill(f, e, mode)
	if closeErr := f.Close(); err == nil && closeErr != nil {
		err = closeErr
	}

	if err != nil {
		return fileError("write a file", path, err)
	}

	return nil
}

// fill writes the content of e to f and sets its mode.
func (p *plan) fill(f *os.File, e *entry, mode os.FileMode) error {
	r, err := p.pack.Open(e.id, gitpack.Blob)
	if err != nil {
		return packError(err)
	}

	// The reader checks the ID of the object again at its end.
	out := &headWriter{w: f, head: nil}
	if _, err = io.Copy(out, r); err != nil {
		return packError(err)
	}

	if out.pointer() {
		e.kind = kindPointer
	}

	if err = f.Chmod(mode); err != nil {
		return fmt.Errorf("set the mode: %w", err)
	}

	return nil
}

// fileError returns err with the operation op and the path. It takes the cause out
// of the errors of the package os, because their text has the path and the target
// of a link as the commit gives them. An error of the pack or the spool stays as it
// is: its path is of the launcher.
func fileError(op, path string, err error) error {
	if !errors.Is(err, errRead) {
		if e, ok := errors.AsType[*os.PathError](err); ok {
			err = e.Err
		}

		if e, ok := errors.AsType[*os.LinkError](err); ok {
			err = e.Err
		}
	}

	return fmt.Errorf("%s of the commit at %s: %w", op, quote(path), err)
}
