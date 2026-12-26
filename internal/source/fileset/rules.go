package fileset

import (
	"encoding/hex"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	maxPath     = 4096
	maxTarget   = 4095 // Linux makes no link with a longer target.
	maxPart     = 255
	maxParts    = 64
	maxProducer = 100
	// maxTarFile is the largest size that a size field of a tar header holds.
	maxTarFile = 1<<33 - 1
	hashLen    = 64
)

// item is an entry with its place in the input.
type item struct {
	entry

	// number is the position in the archive or in the manifest, from 1.
	number int
	// offset is the start of the content in the spool of Convert.
	offset int64
}

func entriesOf(items []item) []entry {
	out := make([]entry, 0, len(items))
	for _, it := range items {
		out = append(out, it.entry)
	}

	return out
}

func refuse(kind error, number int, reason string) error {
	return fmt.Errorf("%w: entry %d %s", kind, number, reason)
}

func tooManyEntries(l Limits) error {
	return fmt.Errorf("%w: more than %d files, links and directories", ErrLimit, l.Entries)
}

// tree is the set of paths of a file set.
type tree struct {
	modes  map[string]entryMode
	dirs   map[string]struct{}
	limits Limits
}

// newTree checks every rule for the entries together. The entries must be in
// the order of the bytes of their paths. A broken rule gives an error of kind.
func newTree(kind error, items []item, l Limits) (*tree, error) {
	t := &tree{modes: make(map[string]entryMode, len(items)), dirs: map[string]struct{}{}, limits: l}

	var content int64

	for i, it := range items {
		if err := checkEntry(kind, it, l); err != nil {
			return nil, err
		}

		if i > 0 && items[i-1].Path >= it.Path {
			return nil, refuse(kind, it.number, "has the path of another entry or is not in order")
		}

		content += it.Size
		if content > l.Content {
			return nil, fmt.Errorf("%w: the files have more than %d bytes", ErrLimit, l.Content)
		}

		t.modes[it.Path] = it.Mode
	}

	for _, it := range items {
		if err := t.addParents(kind, it.Path, it.number); err != nil {
			return nil, err
		}
	}

	for _, it := range items {
		if it.Mode == modeSymlink && !t.reaches(it.Path, it.Target) {
			return nil, refuse(kind, it.number, "is a link whose target is not a file or a directory of the file set")
		}
	}

	return t, nil
}

// addParents adds each directory above p.
func (t *tree) addParents(kind error, p string, number int) error {
	for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
		if _, ok := t.dirs[dir]; ok {
			// The parents of a known directory are known.
			break
		}

		if _, ok := t.modes[dir]; ok {
			return refuse(kind, number, "is below a file or a link")
		}

		t.dirs[dir] = struct{}{}
	}

	if len(t.modes)+len(t.dirs) > t.limits.Entries {
		return tooManyEntries(t.limits)
	}

	return nil
}

// reaches reports whether the target of the link at p is a file or a
// directory of the tree, and not a link, the root or a directory above p.
func (t *tree) reaches(p, target string) bool {
	parts := strings.Split(p, "/")
	dir := parts[:len(parts)-1]
	rest := strings.Split(target, "/")

	for len(rest) > 0 && rest[0] == ".." {
		if len(dir) == 0 {
			return false
		}

		dir, rest = dir[:len(dir)-1], rest[1:]
	}

	resolved := strings.Join(slices.Concat(dir, rest), "/")
	if strings.HasPrefix(p+"/", resolved+"/") {
		return false
	}

	if mode, ok := t.modes[resolved]; ok {
		return mode != modeSymlink
	}

	_, ok := t.dirs[resolved]

	return ok
}

func (t *tree) sortedDirs() []string {
	return slices.Sorted(maps.Keys(t.dirs))
}

// checkEntry checks the rules that need one entry only.
func checkEntry(kind error, it item, l Limits) error {
	if !validPath(it.Path) {
		return badPath(kind, it.number)
	}

	switch it.Mode {
	case modeSymlink:
		if !validTarget(it.Target) {
			return refuse(kind, it.number, "is a link whose target is not a valid relative path")
		}

		if it.Size != 0 || it.SHA256 != "" {
			return refuse(kind, it.number, "is a link with a content")
		}
	case modeFile, modeExecutable:
		if it.Size < 0 || !validHash(it.SHA256) || it.Target != "" {
			return refuse(kind, it.number, "is a file with values that are not valid")
		}

		if it.Size > min(l.File, maxTarFile) {
			return tooLargeFile(it.number, l)
		}
	default:
		return refuse(kind, it.number, "has an unknown mode")
	}

	return nil
}

func tooLargeManifest(l Limits) error {
	return fmt.Errorf("%w: the manifest has more than %d bytes", ErrLimit, l.Manifest)
}

func badPath(kind error, number int) error {
	return refuse(kind, number, "has a path that is not valid")
}

func tooLargeFile(number int, l Limits) error {
	return fmt.Errorf("%w: entry %d has more than %d bytes", ErrLimit, number, min(l.File, maxTarFile))
}

// validText reports whether s is valid UTF-8 with no control character and no
// backslash, and has from 1 to limit bytes.
func validText(s string, limit int) bool {
	return s != "" && len(s) <= limit && utf8.ValidString(s) &&
		!strings.ContainsFunc(s, func(r rune) bool { return r == '\\' || isControl(r) })
}

// isControl reports a control character, U+0000 to U+001F and U+007F to
// U+009F. The format allows every other character in a file name.
func isControl(r rune) bool {
	const (
		firstPrintable = 0x20
		del            = 0x7f
		lastC1         = 0x9f
	)

	return r < firstPrintable || (r >= del && r <= lastC1)
}

func validPath(p string) bool {
	if !validText(p, maxPath) {
		return false
	}

	parts := strings.Split(p, "/")

	return len(parts) <= maxParts && !slices.ContainsFunc(parts, func(s string) bool {
		return s == "" || s == "." || s == ".." || len(s) > maxPart
	})
}

// validTarget reports whether target is relative and in normal form: a part
// ".." is only at the start.
func validTarget(target string) bool {
	if !validText(target, maxTarget) {
		return false
	}

	rest := target
	for rest == ".." || strings.HasPrefix(rest, "../") {
		rest = strings.TrimPrefix(rest[len(".."):], "/")
	}

	if rest == "" {
		// Only parts "..", with no slash at the end.
		return !strings.HasSuffix(target, "/")
	}

	return validPath(rest)
}

func validHash(s string) bool {
	_, err := hex.DecodeString(s)

	return err == nil && len(s) == hashLen && strings.ToLower(s) == s
}

func (p Producer) valid() bool {
	return validText(p.Name, maxProducer) && validText(p.Version, maxProducer)
}
