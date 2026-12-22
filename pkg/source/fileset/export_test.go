package fileset //nolint:testpackage // The write step takes a Set that Read refuses, as if Read had no checks.

import (
	"io"
	"slices"
)

// The entries of a forged set.
type Entry = entry

const (
	File    = modeFile
	Symlink = modeSymlink
)

// Forge returns a Set that no check saw.
func Forge(entries []entry, dirs []string, tarSHA256 string) *Set {
	return &Set{
		digest: "", manifest: nil, entries: slices.Clone(entries), dirs: slices.Clone(dirs),
		tar: blobRef{SHA256: tarSHA256, Size: 0},
	}
}

// TarOf returns the tar file of entries. Each file has the content body.
func TarOf(entries []entry, body string) []byte {
	var out []byte

	for _, e := range entries {
		out = append(out, header(e)...)
		out = append(out, body...)
		out = append(out, make([]byte, padding(int64(len(body))))...)
	}

	return append(out, make([]byte, endSize)...)
}

// CopyContent writes the content of a file of size bytes from r to w.
func CopyContent(w io.Writer, r io.Reader, size int64) error {
	u := &unpacker{src: &source{r: r, err: nil}, r: r, root: nil}

	return u.content(w, entry{Path: "a", Mode: modeFile, Size: size, SHA256: "", Target: ""}, 1)
}

// CheckedLink is the class of a failed check of a link.
func CheckedLink(err error) error { return linkError(1, err) }
