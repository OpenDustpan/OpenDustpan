package checkout

import (
	"context"
	"fmt"
	"io"
	"os"

	"opendustpan.org/opendustpan/pkg/source/gitpack"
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
		return fmt.Errorf("make a directory of the commit: %w", err)
	}

	if err := dir.Chmod(path, modeDirectory); err != nil {
		return fmt.Errorf("set the mode of a directory of the commit: %w", err)
	}

	return nil
}

func (p *plan) writeLink(dir *os.Root, path string, e *entry) error {
	if e.kind != kindLink {
		return nil
	}

	target, err := p.content(e.id, gitpack.Blob, maxTarget)
	if err != nil {
		return fmt.Errorf("read the link %q of the commit: %w", path, err)
	}

	if err = dir.Symlink(string(target), path); err != nil {
		return fmt.Errorf("make a link of the commit: %w", err)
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
		return fmt.Errorf("make a file of the commit: %w", err)
	}

	err = p.fill(f, e, mode)
	if closeErr := f.Close(); err == nil && closeErr != nil {
		err = closeErr
	}

	if err != nil {
		return fmt.Errorf("write the file %q of the commit: %w", path, err)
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
	if _, err = io.Copy(f, r); err != nil {
		return packError(err)
	}

	if err = f.Chmod(mode); err != nil {
		return fmt.Errorf("set the mode: %w", err)
	}

	return nil
}
