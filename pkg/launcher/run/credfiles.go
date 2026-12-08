package run

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// credFileNameRe is the allowlist of the name of a credential file. It is the
// same rule as the name of a file in exports.files of a profile.
var credFileNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// writeProfileFiles writes the credential files of a tool step into the
// directory profile of stepDir, and returns one line NAME=PATH for each file.
// The path is the path of the file, never its content.
//
// The checks run before any write. The launcher refuses a name, a variable, a
// count or a size that is not valid, and a file that the step user does not
// own. With a step user, each write is one child with the credential of the
// step user, and the content goes to the child over its standard input. The
// launcher user makes no file in that case.
func writeProfileFiles(files []protocol.CredentialFile, id stepIdentity, stepDir string) ([]string, error) {
	if len(files) == 0 {
		return nil, nil
	}

	if err := checkCredentialFiles(files); err != nil {
		return nil, err
	}

	if err := id.mkdirProfile(stepDir); err != nil {
		return nil, fmt.Errorf("make the profile directory: %w", err)
	}

	lines := make([]string, 0, len(files))

	for _, f := range files {
		// The content goes to the child over its standard input, never in an
		// argument or a variable.
		if err := id.writeProfile(stepDir, f.Name, bytes.NewReader(f.Content)); err != nil {
			return nil, fmt.Errorf("write the credential file %q: %w", f.Name, err)
		}

		if err := checkProfileFile(stepDir, f.Name, id.owner()); err != nil {
			return nil, err
		}

		lines = append(lines, f.PathVariable+"="+filepath.Join(stepDir, profileDir, f.Name))
	}

	return lines, nil
}

// checkCredentialFiles refuses a count or a size over the limits, a name or a
// variable that is not valid, and a name or a variable that is given twice.
func checkCredentialFiles(files []protocol.CredentialFile) error {
	// Defense in depth: the save of exports.files checks the count, but it cannot
	// know the size of a value. This check does not rely on the save or on the
	// checks of the child.
	if err := checkCredentialLimits(files); err != nil {
		return err
	}

	names := make(map[string]struct{}, len(files))
	variables := make(map[string]struct{}, len(files))

	for _, f := range files {
		// Defense in depth: the save and the child check the name too; this check stays
		// so that a caller of this function cannot write a name that the save refuses.
		if err := checkCredentialName(f.Name); err != nil {
			return err
		}

		if _, dup := names[f.Name]; dup {
			return fmt.Errorf("%w: the file %q is named twice", launcher.ErrCredentialFile, f.Name)
		}

		names[f.Name] = struct{}{}

		// Defense in depth: the save of exports.files and checkExports call
		// CheckFileVariable too; this call stays so that a caller of this function
		// cannot set a variable that the save refuses.
		if err := profile.CheckFileVariable(f.PathVariable); err != nil {
			return fmt.Errorf("%w: %w", launcher.ErrCredentialVar, err)
		}

		if _, dup := variables[f.PathVariable]; dup {
			return fmt.Errorf("%w: the variable %s names two files", launcher.ErrCredentialVar, f.PathVariable)
		}

		variables[f.PathVariable] = struct{}{}
	}

	return nil
}

// checkCredentialLimits refuses more than MaxCredentialFiles files, a file
// larger than MaxCredentialFileBytes, and more than MaxCredentialBytes in total.
func checkCredentialLimits(files []protocol.CredentialFile) error {
	if len(files) > launcher.MaxCredentialFiles {
		return fmt.Errorf("%w: %d files, the limit is %d",
			launcher.ErrCredentialFile, len(files), launcher.MaxCredentialFiles)
	}

	total := 0

	for _, f := range files {
		if len(f.Content) > launcher.MaxCredentialFileBytes {
			return fmt.Errorf("%w: the file %q holds %d bytes, the limit is %d",
				launcher.ErrCredentialFile, f.Name, len(f.Content), launcher.MaxCredentialFileBytes)
		}

		total += len(f.Content)
	}

	if total > launcher.MaxCredentialBytes {
		return fmt.Errorf("%w: the files hold %d bytes in total, the limit is %d",
			launcher.ErrCredentialFile, total, launcher.MaxCredentialBytes)
	}

	return nil
}

// checkCredentialName refuses a name that is not a file name of the allowlist,
// or that holds "..".
func checkCredentialName(name string) error {
	if !credFileNameRe.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("%w: %q is not a file name", launcher.ErrCredentialFile, name)
	}

	return nil
}

// checkProfileFile checks the file name in the profile directory of stepDir: a
// regular file with mode 0600, and the owner and the group want. It opens the
// file without following a link, and reads the owner with fstat on the open
// descriptor.
func checkProfileFile(stepDir, name string, want launcher.Owner) error {
	root, err := os.OpenRoot(filepath.Join(stepDir, profileDir))
	if err != nil {
		return fmt.Errorf("%w: open the profile directory: %w", ErrStepOwner, err)
	}

	defer closeRoot(root)

	// os.Root follows a link inside the root and ignores the no-follow flag
	// for it, and an open of a FIFO can block. So the check looks at the entry
	// itself first. The checks of the open file below stay: they do not rely
	// on this one, and this one does not rely on them.
	link, err := root.Lstat(name)
	if err != nil {
		return fmt.Errorf("%w: stat the credential file entry: %w", ErrStepOwner, err)
	}

	if !link.Mode().IsRegular() {
		return fmt.Errorf("%w: the credential file entry is not a regular file", ErrStepOwner)
	}

	f, err := openProfileFile(root, name)
	if err != nil {
		return err
	}

	defer closeQuietly(f)

	return checkOpenProfileFile(f, want)
}

// openProfileFile opens the file name in root for reading. The flag O_NONBLOCK
// keeps the open from blocking on a FIFO. The flag O_NOFOLLOW has no effect on
// a link that points inside the root, because os.Root follows such a link
// itself: the lstat in checkProfileFile refuses it. The flag stays as one more
// layer.
func openProfileFile(root *os.Root, name string) (*os.File, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: open the credential file: %w", ErrStepOwner, err)
	}

	return f, nil
}

// checkOpenProfileFile checks the open file f: a regular file with mode 0600,
// and the owner and the group want. It reads the type, the mode and the owner
// with fstat on the open descriptor.
//
// Defense in depth: checkProfileFile looks at the entry with lstat first. This
// check stays so that a file that changed type between that look and the open
// is still refused.
func checkOpenProfileFile(f *os.File, want launcher.Owner) error {
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("%w: stat the credential file: %w", ErrStepOwner, err)
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm() != ownerFileMode ||
		st.Uid != want.UID || st.Gid != want.GID {
		return fmt.Errorf("%w: the credential file has another type, owner or mode", ErrStepOwner)
	}

	return nil
}
