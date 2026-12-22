package fileset //nolint:testpackage // The write step takes a Set that Read refuses, as if Read had no checks.

import "slices"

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
