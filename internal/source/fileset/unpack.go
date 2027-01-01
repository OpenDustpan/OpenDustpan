package fileset

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"
)

const (
	dirMode     = 0o755
	privateMode = 0o600
)

// CheckTar reads all of r and returns ErrCorrupt when it is not the tar file of s, or the
// error of r. Unpack makes the same check, but only after it wrote the files.
func (s *Set) CheckTar(r io.Reader) error {
	h := sha256.New()

	n, err := io.Copy(h, io.LimitReader(r, s.tar.Size+1))
	if err != nil {
		return fmt.Errorf("read the tar file: %w", err)
	}

	if n != s.tar.Size || hex.EncodeToString(h.Sum(nil)) != s.tar.SHA256 {
		return fmt.Errorf("%w: the tar file does not match the manifest", ErrCorrupt)
	}

	return nil
}

// Unpack reads the tar file of s from r and writes its files to the empty
// directory root. It parses no header: it makes each header from the manifest
// and compares the bytes. It writes the links last, so no file goes through a
// link.
//
// It returns ErrCorrupt for a tar file that is not the one of the manifest, or
// an error of r or root. After an error, root holds files that are not
// complete, so the caller removes it and uses nothing from it.
func (s *Set) Unpack(r io.Reader, root *os.Root) error {
	h := sha256.New()
	u := &unpacker{src: &source{r: r, err: nil}, r: nil, root: root}
	u.r = io.TeeReader(u.src, h)

	for _, dir := range s.dirs {
		if err := u.mkdir(dir); err != nil {
			return err
		}
	}

	for i, e := range s.entries {
		if err := u.entry(e, i+1); err != nil {
			return err
		}
	}

	if err := u.end(); err != nil {
		return err
	}

	// Defense in depth: each byte was compared with the manifest above. This
	// check does not rely on those compares.
	if hex.EncodeToString(h.Sum(nil)) != s.tar.SHA256 {
		return fmt.Errorf("%w: the tar file does not match the manifest", ErrCorrupt)
	}

	for i, e := range s.entries {
		if e.Mode != modeSymlink {
			continue
		}

		if err := u.link(e, i+1); err != nil {
			return err
		}
	}

	return nil
}

type unpacker struct {
	src  *source
	r    io.Reader
	root *os.Root
}

func (u *unpacker) mkdir(dir string) error {
	if err := u.root.Mkdir(dir, dirMode); err != nil {
		return fmt.Errorf("make a directory of the file set: %w", withoutPath(err))
	}

	// The umask can remove bits from the mode of Mkdir.
	if err := u.root.Chmod(dir, dirMode); err != nil {
		return fmt.Errorf("set the mode of a directory of the file set: %w", withoutPath(err))
	}

	return nil
}

// entry checks the header of e and writes the content of a file.
func (u *unpacker) entry(e entry, number int) error {
	if err := u.expect(header(e)); err != nil {
		return err
	}

	if e.Mode == modeSymlink {
		return nil
	}

	return u.writeFile(e, number)
}

// end checks that the tar file ends after its last entry.
func (u *unpacker) end() error {
	if err := u.expect(make([]byte, endSize)); err != nil {
		return err
	}

	switch _, err := io.ReadFull(u.r, make([]byte, 1)); {
	case err == nil:
		return fmt.Errorf("%w: data after the end of the tar file", ErrCorrupt)
	case errors.Is(err, io.EOF):
		return nil
	default:
		return u.failed(err)
	}
}

// expect reads len(want) bytes and compares them with want.
func (u *unpacker) expect(want []byte) error {
	got := make([]byte, len(want))
	if _, err := io.ReadFull(u.r, got); err != nil {
		return u.failed(err)
	}

	if !bytes.Equal(got, want) {
		return fmt.Errorf("%w: the tar file does not match the manifest", ErrCorrupt)
	}

	return nil
}

// failed gives the cause of a failed read of the tar file.
func (u *unpacker) failed(err error) error {
	if u.src.err != nil {
		return fmt.Errorf("read the tar file: %w", u.src.err)
	}

	return fmt.Errorf("%w: the tar file ends early: %w", ErrCorrupt, err)
}

func (u *unpacker) writeFile(e entry, number int) (err error) {
	// Defense in depth: root is empty and the paths are checked. O_EXCL
	// stays, so that a file or a link that is there already stops the write.
	// O_NOFOLLOW says the same for a link only.
	f, err := u.root.OpenFile(e.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, privateMode)
	if err != nil {
		return failedAt(number, err)
	}

	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = failedAt(number, cerr)
		}
	}()

	if cerr := u.content(f, e, number); cerr != nil {
		return cerr
	}

	if err = f.Chmod(e.Mode.perm()); err != nil {
		return failedAt(number, err)
	}

	return u.expect(make([]byte, padding(e.Size)))
}

// content copies the content of e to w and checks its hash.
func (u *unpacker) content(w io.Writer, e entry, number int) error {
	h := sha256.New()
	out := &sink{w: w, err: nil}

	if _, err := io.CopyN(io.MultiWriter(out, h), u.r, e.Size); err != nil {
		if out.err != nil {
			return failedAt(number, out.err)
		}

		return u.failed(err)
	}

	if hex.EncodeToString(h.Sum(nil)) != e.SHA256 {
		return refuse(ErrCorrupt, number, "does not match its hash")
	}

	return nil
}

func (u *unpacker) link(e entry, number int) error {
	if err := u.root.Symlink(e.Target, e.Path); err != nil {
		return failedAt(number, err)
	}

	// Defense in depth: Read checks each target. This check does not rely on
	// it: Stat follows the link and refuses a target outside root.
	if _, err := u.root.Stat(e.Path); err != nil {
		if rerr := u.root.Remove(e.Path); rerr != nil {
			return failedAt(number, rerr)
		}

		return linkError(number, err)
	}

	return nil
}

// linkError tells a link that leaves the file set from a failed device. The os
// package has no value for a path that leaves a root, but that error is not
// one of the operating system.
func linkError(number int, err error) error {
	var errno syscall.Errno

	bad := errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP)
	if errors.As(err, &errno) && !bad {
		return failedAt(number, err)
	}

	return refuse(ErrCorrupt, number, "is a link that does not stay in the file set")
}

// failedAt gives the cause of a failed write of an entry, with no path: a path
// comes from the archive.
func failedAt(number int, err error) error {
	return fmt.Errorf("write entry %d of the file set: %w", number, withoutPath(err))
}

func withoutPath(err error) error {
	var (
		pathErr *fs.PathError
		linkErr *os.LinkError
	)

	switch {
	case errors.As(err, &pathErr):
		return pathErr.Err
	case errors.As(err, &linkErr):
		return linkErr.Err
	default:
		return err
	}
}
