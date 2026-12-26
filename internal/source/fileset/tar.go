package fileset

import (
	"fmt"
	"os"
	"strconv"
	"unicode/utf8"
)

const (
	blockSize = 512
	// endSize is the size of the two zero blocks at the end of a tar file.
	endSize = 2 * blockSize
	// maxEntryOverhead is the most that one entry adds to its content.
	maxEntryOverhead = 10_240

	nameLen     = 100
	ownerLen    = 32
	shortField  = 8
	longField   = 12
	fileMode    = 0o644
	execMode    = 0o755
	linkMode    = 0o777
	typeFile    = '0'
	typeSymlink = '2'
	typePAX     = 'x'
)

// header returns the exact header blocks of e. The encoder is here and not the
// one of archive/tar, because that one can change between Go versions.
func header(e entry) []byte {
	name, link := e.Path, e.Target

	var records string

	if !fitsField(name) {
		records += paxRecord("path", name)
		name = ""
	}

	if !fitsField(link) {
		records += paxRecord("linkpath", link)
		link = ""
	}

	var out []byte

	if records != "" {
		size := int64(len(records))
		out = append(out, ustar("PaxHeader", "", typePAX, fileMode, size)...)
		out = append(out, records...)
		out = append(out, make([]byte, padding(size))...)
	}

	if e.Mode == modeSymlink {
		return append(out, ustar(name, link, typeSymlink, linkMode, 0)...)
	}

	return append(out, ustar(name, "", typeFile, int64(e.Mode.perm()), e.Size)...)
}

// perm returns the permission bits of a file.
func (m entryMode) perm() os.FileMode {
	if m == modeExecutable {
		return execMode
	}

	return fileMode
}

func fitsField(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}

	return len(s) <= nameLen
}

// paxRecord returns "<length> <key>=<value>\n". The length counts the whole
// record, its own digits included.
func paxRecord(key, value string) string {
	rest := " " + key + "=" + value + "\n"
	size := len(rest)

	for {
		next := len(rest) + len(strconv.Itoa(size))
		if next == size {
			return strconv.Itoa(size) + rest
		}

		size = next
	}
}

// ustar returns one header block. It writes the fields in the order of the
// format, each one with its full width.
func ustar(name, link string, typeflag byte, mode, size int64) []byte {
	b := make([]byte, 0, blockSize)
	text := func(width int, v string) {
		field := make([]byte, width)
		copy(field, v)
		b = append(b, field...)
	}
	octal := func(width int, v int64) { b = fmt.Appendf(b, "%0*o\x00", width-1, v) }

	text(nameLen, name)
	octal(shortField, mode)
	octal(shortField, 0) // The user ID.
	octal(shortField, 0) // The group ID.
	octal(longField, size)
	octal(longField, 0) // The time.

	// The sum counts its own field as spaces.
	sumAt := len(b)
	b = append(b, "        "...)
	b = append(b, typeflag)
	text(nameLen, link)
	b = append(b, "ustar\x0000"...)
	text(ownerLen, "")
	text(ownerLen, "")
	octal(shortField, 0) // The major device number.
	octal(shortField, 0) // The minor device number.

	var sum int64
	for _, c := range b {
		sum += int64(c)
	}

	copy(b[sumAt:], fmt.Sprintf("%06o\x00 ", sum))
	text(blockSize-len(b), "")

	return b
}

// padding returns the number of zero bytes after a content of size bytes.
func padding(size int64) int64 {
	return (blockSize - size%blockSize) % blockSize
}

func tarSize(entries []entry) int64 {
	total := int64(endSize)
	for _, e := range entries {
		total += int64(len(header(e))) + e.Size + padding(e.Size)
	}

	return total
}
