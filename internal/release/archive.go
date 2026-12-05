package release

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"time"
)

// The modes of the archive entries: one mode for each kind of entry, so that
// the umask and the modes of the source files do not change the archive.
const (
	fileMode = 0o644
	execMode = 0o755
)

// errNotPackable is returned when the staging directory holds an entry that
// the archive cannot hold.
var errNotPackable = errors.New("the staging directory holds an entry that is not a file or a directory")

// topLevelNames are the names that an archive holds at its root.
func topLevelNames() []string {
	return []string{licenseName, readmeName, BinaryName, thirdPartyName}
}

// packArchive writes the reproducible archive of the files in src to w.
//
// The bytes depend only on the names and the contents of the files: entries
// in name order with each directory before its children, owner 0:0 with no
// owner names, the epoch as time, mode 0644 for a file and 0755 for a
// directory and for the binary, and a gzip header with no name and no time.
func packArchive(w io.Writer, src *os.Root) error {
	zw, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return fmt.Errorf("gzip writer: %w", err)
	}

	tw := tar.NewWriter(zw)

	// fs.WalkDir visits the entries of each directory in name order and each
	// directory before its children.
	err = fs.WalkDir(src.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if name == "." {
			return nil
		}

		return packEntry(tw, src, name, d)
	})
	if err != nil {
		return fmt.Errorf("pack the staging directory: %w", err)
	}

	if err := tw.Close(); err != nil {
		return fmt.Errorf("tar writer: %w", err)
	}

	if err := zw.Close(); err != nil {
		return fmt.Errorf("gzip writer: %w", err)
	}

	return nil
}

// packEntry writes the header and the contents of one entry.
func packEntry(tw *tar.Writer, src *os.Root, name string, d fs.DirEntry) error {
	if path.Dir(name) == "." && !isTopLevel(name) {
		return fmt.Errorf("%w: %s", errNotPackable, shown(name))
	}

	hdr := &tar.Header{
		Name:     name,
		Mode:     fileMode,
		Uid:      0,
		Gid:      0,
		ModTime:  time.Unix(0, 0),
		Typeflag: tar.TypeReg,
		Format:   tar.FormatGNU,
	}

	switch {
	case d.IsDir():
		hdr.Name += "/"
		hdr.Mode = execMode
		hdr.Typeflag = tar.TypeDir

		return writeHeader(tw, hdr)
	case d.Type().IsRegular():
	default:
		return fmt.Errorf("%w: %s", errNotPackable, shown(name))
	}

	if name == BinaryName {
		hdr.Mode = execMode
	}

	f, err := src.Open(name)
	if err != nil {
		return fmt.Errorf("open %s: %w", shown(name), err)
	}
	defer f.Close() //nolint:errcheck // A file opened for reading: a close error loses no data.

	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat %s: %w", shown(name), err)
	}

	// Defense in depth: fs.WalkDir saw a regular file too; this check stays
	// so that a file that changed into another kind after the walk is not
	// packed. It does not rely on the walk.
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s", errNotPackable, shown(name))
	}

	hdr.Size = info.Size()
	if err := writeHeader(tw, hdr); err != nil {
		return err
	}

	if _, err := io.Copy(tw, f); err != nil {
		return fmt.Errorf("pack %s: %w", shown(name), err)
	}

	return nil
}

func writeHeader(tw *tar.Writer, hdr *tar.Header) error {
	if err := tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("tar header of %s: %w", shown(hdr.Name), err)
	}

	return nil
}

func isTopLevel(name string) bool {
	return slices.Contains(topLevelNames(), name)
}
