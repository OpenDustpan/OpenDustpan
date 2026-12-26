package checkout

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"opendustpan.org/opendustpan/pkg/launcher/internal/gitpack"
)

const (
	// maxPath and maxName are the limits of Linux for a path and for one name.
	// Most file systems refuse more.
	maxPath = 4096
	maxName = 255
	// maxTarget is the limit of Linux for the target of a symbolic link.
	maxTarget = 4095
	// maxDepth is the largest number of directories above a file. The cost of a
	// file grows with it.
	maxDepth = 128

	// top is the parent of an entry at the top of the commit.
	top = -1
)

// kind is the kind of an entry of a commit.
type kind int

const (
	kindFile kind = iota
	kindExecutable
	kindLink
	kindDirectory
	// kindModule is a submodule. It is an empty directory.
	kindModule
)

// kindOf returns the kind of a mode of a tree. Git writes the first five modes.
// Old versions and other tools wrote the last two, and git reads them as a
// regular file and as a directory.
func kindOf(mode string) (kind, bool) {
	switch mode {
	case "100644", "100664":
		return kindFile, true
	case "100755":
		return kindExecutable, true
	case "120000":
		return kindLink, true
	case "40000", "040000":
		return kindDirectory, true
	case "160000":
		return kindModule, true
	default:
		return 0, false
	}
}

// entry is one file, link or directory. It names its parent and not its path,
// and not the target of a link, because a small commit can have paths and
// targets of gigabytes together.
type entry struct {
	name string
	id   string
	// parent is the index of the directory of the entry, or top.
	parent int
	// depth is the number of the parent directories, and length the length of
	// the path.
	depth  int
	length int
	kind   kind
}

// plan is the list of everything that a commit writes. Only newPlan makes one,
// after every check of the content.
type plan struct {
	pack *gitpack.Pack
	// entries has each directory before its content.
	entries []entry
}

// planner makes a plan.
type planner struct {
	*plan

	limits Limits
	idSize int
	bytes  int64
}

// newPlan walks the trees of the commit of s and checks everything that the
// commit reaches.
func newPlan(pack *gitpack.Pack, s Source, l Limits) (*plan, error) {
	p := &planner{plan: &plan{pack: pack, entries: nil}, limits: l, idSize: hex.DecodedLen(len(s.Commit)), bytes: 0}

	root, err := p.root(s.Commit)
	if err != nil {
		return nil, err
	}

	if err := p.tree(root, top); err != nil {
		return nil, err
	}

	// The list grows while the loop reads it: tree adds the content of each
	// directory at its end. So one tree is in memory at a time.
	for i := 0; ; i++ {
		if i == len(p.entries) {
			return p.plan, nil
		}

		if p.entries[i].kind != kindDirectory {
			continue
		}

		if err := p.tree(p.entries[i].id, i); err != nil {
			return nil, err
		}
	}
}

// root returns the ID of the tree of the commit.
func (p *planner) root(commit string) (string, error) {
	const field = "tree "

	r, err := p.pack.Open(commit, gitpack.Commit)
	if err != nil {
		return "", packError(err)
	}

	head := make([]byte, len(field)+len(commit)+1)

	n, err := io.ReadFull(r, head)
	if err == nil {
		// The read to the end checks the ID of the commit again.
		_, err = io.Copy(io.Discard, r)
	}

	// A short commit is an error of its content, and not of a file.
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", packError(err)
	}

	if n < len(head) || !bytes.HasPrefix(head, []byte(field)) || head[n-1] != '\n' {
		return "", fmt.Errorf("%w: commit %s names no tree", ErrCorrupt, commit)
	}

	return string(head[len(field) : n-1]), nil
}

// tree adds the entries of the tree id, which is the content of the directory
// with the index parent.
func (p *planner) tree(id string, parent int) error {
	data, err := p.content(id, gitpack.Tree, p.limits.Tree)
	if err != nil {
		return fmt.Errorf("the directory %s: %w", quote(p.path(parent)), err)
	}

	seen := map[string]struct{}{}
	in := bufio.NewReader(bytes.NewReader(data))

	for {
		next, err := p.next(in)
		if err != nil {
			return fmt.Errorf("%w: the tree of the directory %s is broken", ErrCorrupt, quote(p.path(parent)))
		}

		if next.mode == "" {
			return nil
		}

		e := entry{name: next.name, id: next.id, parent: parent, depth: 0, length: len(next.name), kind: 0}
		if parent != top {
			e.depth = p.entries[parent].depth + 1
			e.length += p.entries[parent].length + 1
		}

		if _, ok := seen[e.name]; ok {
			return p.refuse(&e, "two entries have this name")
		}

		seen[e.name] = struct{}{}

		if err := p.add(&e, next.mode); err != nil {
			return err
		}
	}
}

// errBroken reports a tree that ends in an entry. The caller adds the path.
var errBroken = errors.New("a broken tree")

// part is one entry of a tree object.
type part struct {
	mode string
	name string
	id   string
}

// next returns the next entry of a tree. The mode is empty at the end.
func (p *planner) next(in *bufio.Reader) (part, error) {
	var none part

	mode, err := in.ReadString(' ')
	if err != nil && mode == "" {
		return none, nil
	}

	if err != nil {
		return none, errBroken
	}

	name, err := in.ReadString(0)
	if err != nil {
		return none, errBroken
	}

	key := make([]byte, p.idSize)
	if _, err = io.ReadFull(in, key); err != nil {
		return none, errBroken
	}

	// The space of the mode stays when it is empty, so an empty mode is not the
	// end of the tree.
	return part{mode: mode, name: name[:len(name)-1], id: hex.EncodeToString(key)}, nil
}

// add checks one entry and adds it to the plan.
func (p *planner) add(e *entry, mode string) error {
	k, ok := kindOf(strings.TrimSuffix(mode, " "))
	if !ok {
		return p.refuse(e, "its mode is not known")
	}

	e.kind = k

	if err := p.checkName(e); err != nil {
		return err
	}

	if len(p.entries) >= p.limits.Entries {
		return fmt.Errorf("%w: the commit has more than %d files, links and directories", ErrTooLarge,
			p.limits.Entries)
	}

	if err := p.checkObject(e); err != nil {
		return err
	}

	p.entries = append(p.entries, *e)

	return nil
}

// checkName refuses a name that is not one part of a path, or that a file
// system can read as ".git".
func (p *planner) checkName(e *entry) error {
	switch {
	case len(e.name) > maxName:
		return fmt.Errorf("%w: a name in the directory %s has more than %d bytes", ErrTooLarge, quote(p.path(e.parent)),
			maxName)
	case e.length > maxPath:
		return fmt.Errorf("%w: a path in the directory %s has more than %d bytes", ErrTooLarge, quote(p.path(e.parent)),
			maxPath)
	case e.depth > maxDepth:
		return fmt.Errorf("%w: a path in the directory %s has more than %d directories", ErrTooLarge,
			quote(p.path(e.parent)), maxDepth)
	case e.name == "", e.name == ".", e.name == "..", strings.ContainsRune(e.name, '/'):
		return p.refuse(e, "its name is not allowed")
	case isGitDirectory(e.name):
		return p.refuse(e, "a file system can read its name as .git")
	default:
		return nil
	}
}

// isGitDirectory reports whether a file system can read name as ".git", or as a
// path with ".git" in it: some file systems ignore some characters, and NTFS
// ignores the end of a name after dots, spaces or a colon, has the short name
// "git~1" and takes a backslash as a slash. The rule is the same on each platform,
// so one commit gives one answer.
func isGitDirectory(name string) bool {
	name = ignorable.ReplaceAllString(name, "")

	for part := range strings.SplitSeq(name, `\`) {
		part, _, _ = strings.Cut(part, ":")
		part = strings.TrimRight(part, ". ")

		if strings.EqualFold(part, ".git") || strings.EqualFold(part, "git~1") {
			return true
		}
	}

	return false
}

// ignorable is the property Default_Ignorable_Code_Point of Unicode. HFS+ ignores
// some of these characters in a name, and a directory of Linux that does not tell
// case apart can ignore each of them. The package unicode has only a part of the
// property.
var ignorable = regexp.MustCompile(`[\x{ad}\x{34f}\x{61c}\x{115f}-\x{1160}\x{17b4}-\x{17b5}\x{180b}-\x{180f}` +
	`\x{200b}-\x{200f}\x{202a}-\x{202e}\x{2060}-\x{206f}\x{3164}\x{fe00}-\x{fe0f}\x{feff}\x{ffa0}` +
	`\x{fff0}-\x{fff8}\x{1bca0}-\x{1bca3}\x{1d173}-\x{1d17a}\x{e0000}-\x{e0fff}]`)

// checkObject checks the object of an entry and counts its bytes.
func (p *planner) checkObject(e *entry) error {
	switch e.kind {
	case kindModule, kindDirectory:
		// The commit of a submodule is in another repository. The walk reads the
		// tree of a directory later.
		return nil
	case kindLink:
		if err := p.checkTarget(e); err != nil {
			return err
		}

		return p.count(e)
	case kindFile, kindExecutable:
		return p.count(e)
	default:
		return p.refuse(e, "its mode is not known")
	}
}

// checkTarget checks the target of the link e.
func (p *planner) checkTarget(e *entry) error {
	target, err := p.content(e.id, gitpack.Blob, maxTarget)
	if err != nil {
		return fmt.Errorf("the link %s: %w", quote(p.join(e)), err)
	}

	if !insideTarget(string(target), e.depth) {
		return p.refuse(e, "the target of the link is not allowed")
	}

	return nil
}

// count adds the size of the blob of e to the sum of the files.
func (p *planner) count(e *entry) error {
	size, err := p.pack.Size(e.id, gitpack.Blob)
	if err != nil {
		return p.objectError(e, err)
	}

	if size > p.limits.Bytes-p.bytes {
		return fmt.Errorf("%w: the files of the commit have more than %d bytes", ErrTooLarge, p.limits.Bytes)
	}

	p.bytes += size

	return nil
}

// insideTarget reports whether the target of a link with depth parent
// directories stays in the checkout. The parents of a link are real
// directories, so ".." at the start of the target goes up exactly one directory
// each. After a name, the target can go through another link, and then ".." has
// no exact meaning, so it is refused there.
func insideTarget(target string, depth int) bool {
	if target == "" || target[0] == '/' || strings.ContainsRune(target, 0) {
		return false
	}

	up, down := 0, false

	for part := range strings.SplitSeq(target, "/") {
		switch part {
		case "", ".":
		case "..":
			up++

			if down || up > depth {
				return false
			}
		default:
			down = true
		}
	}

	return true
}

// refuse returns ErrCorrupt with the path of e.
func (p *planner) refuse(e *entry, why string) error {
	return fmt.Errorf("%w: %s: %s", ErrCorrupt, quote(p.join(e)), why)
}

func (p *planner) objectError(e *entry, err error) error {
	return fmt.Errorf("%s: %w", quote(p.join(e)), packError(err))
}

// path returns the path of the entry with the index i, or "." for top.
func (p *plan) path(i int) string {
	if i == top {
		return "."
	}

	return p.join(&p.entries[i])
}

// maxNamed is the largest number of submodules that missing names.
const maxNamed = 5

// missing returns one line that names the submodules of the commit, or an empty text. The
// pack has no file of a submodule.
func (p *plan) missing() string {
	var names []string

	count := 0

	for i := range p.entries {
		if p.entries[i].kind != kindModule {
			continue
		}

		if len(names) < maxNamed {
			names = append(names, quote(p.path(i)))
		}

		count++
	}

	if count == 0 {
		return ""
	}

	text := fmt.Sprintf("the job has no files of %d submodule(s): each has an empty directory: %s", count,
		strings.Join(names, ", "))
	if count > maxNamed {
		text += fmt.Sprintf(" and %d more", count-maxNamed)
	}

	return text
}

// join returns the path of e.
func (p *plan) join(e *entry) string {
	b := make([]byte, e.length)

	for end := e.length; ; e = &p.entries[e.parent] {
		end -= copy(b[end-len(e.name):], e.name)
		if e.parent == top {
			return string(b)
		}

		end--
		b[end] = '/'
	}
}

// content returns the content of an object that has at most limit bytes.
func (p *plan) content(id string, t gitpack.Type, limit int64) ([]byte, error) {
	size, err := p.pack.Size(id, t)
	if err != nil {
		return nil, packError(err)
	}

	if size > limit {
		return nil, fmt.Errorf("%w: the %s has %d bytes, and the limit is %d", ErrTooLarge, t, size, limit)
	}

	r, err := p.pack.Open(id, t)
	if err != nil {
		return nil, packError(err)
	}

	b := make([]byte, size)
	if _, err = io.ReadFull(r, b); err != nil {
		return nil, packError(err)
	}

	return b, nil
}
