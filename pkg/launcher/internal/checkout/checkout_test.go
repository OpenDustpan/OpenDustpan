package checkout_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/internal/testchild"
	"opendustpan.org/opendustpan/pkg/launcher/internal/checkout"
	"opendustpan.org/opendustpan/pkg/launcher/internal/gitpack"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// git runs the git command cmd in dir with no configuration of the host, and
// returns its output. Each command has fixed arguments: the values of a test go in
// through the directory, the environment and the input.
func git(t *testing.T, cmd *exec.Cmd, dir string) []byte {
	t.Helper()

	cmd.Dir = dir
	cmd.Env = append(cmd.Env,
		"PATH="+os.Getenv("PATH"), "HOME="+dir, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_AUTHOR_DATE=1700000000 +0000",
		"GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com", "GIT_COMMITTER_DATE=1700000000 +0000",
	)

	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s: %v", strings.Join(cmd.Args, " "), err)
	}

	return out
}

// alone reports whether the test runs in a process of its own. If it does not,
// alone runs it again in a child process: the test measures or changes something
// that belongs to the whole process.
func alone(t *testing.T) bool {
	t.Helper()

	const marker = "DUSTPAN_TEST_ALONE"

	if os.Getenv(marker) != "" {
		return true
	}

	out, err := testchild.Run(t, "^"+t.Name()+"$", marker+"=1")

	// A filter that matches no test gives no error, so the output must name the test.
	if err != nil || !strings.Contains(out, "--- PASS: "+t.Name()+" ") {
		t.Errorf("the test in its own process: %v\n%s", err, out)
	}

	return false
}

// repository makes a repository with each kind of entry and returns its
// directory.
func repository(t *testing.T, format gitpack.Format) string {
	t.Helper()

	dir := t.TempDir()
	start := exec.CommandContext(t.Context(), "git", "init", "-q", "-b", "main")
	start.Env = []string{"GIT_DEFAULT_HASH=" + string(format)}
	git(t, start, dir)

	for _, end := range []string{"", "one", "two"} {
		for _, f := range []struct {
			name, body string
			mode       os.FileMode
		}{
			{"main.tf", strings.Repeat("a line of the file\n", 4000) + end, 0o644},
			{"empty", "", 0o644},
			{"bin/run", "#!/bin/sh\n", 0o755},
			{"a/b/c/x.tf", "x" + end, 0o644},
			{"a/n\u00e4me with \u00fc\n", "y", 0o644},
		} {
			path := filepath.Join(dir, f.name)
			err := errors.Join(
				os.MkdirAll(filepath.Dir(path), 0o750),
				os.WriteFile(path, []byte(f.body), f.mode),
				os.Chmod(path, f.mode),
			)
			if err != nil {
				t.Fatalf("write a file: %v", err)
			}
		}

		git(t, exec.CommandContext(t.Context(), "git", "add", "main.tf", "empty", "bin", "a"), dir)
		git(t, exec.CommandContext(t.Context(), "git", "commit", "-q", "-m", "a version"), dir)
	}

	for name, to := range map[string]string{"a/b/up": "../../main.tf", "top": "a/b", "lost": "no/file"} {
		if err := os.Symlink(to, filepath.Join(dir, name)); err != nil {
			t.Fatalf("make a link: %v", err)
		}
	}

	head := strings.TrimSpace(string(git(t, exec.CommandContext(t.Context(), "git", "rev-parse", "HEAD"), dir)))
	module := exec.CommandContext(t.Context(), "git", "update-index", "--index-info")
	module.Stdin = strings.NewReader("160000 " + strings.Repeat("1", len(head)) + "\tmodule\n")

	git(t, exec.CommandContext(t.Context(), "git", "add", "a/b/up", "top", "lost"), dir)
	git(t, module, dir)
	git(t, exec.CommandContext(t.Context(), "git", "commit", "-q", "-m", "links and a module"), dir)

	return dir
}

func TestWriteFromGit(t *testing.T) {
	t.Parallel()

	for _, format := range []gitpack.Format{gitpack.SHA1, gitpack.SHA256} {
		t.Run(string(format), func(t *testing.T) {
			t.Parallel()

			dir := repository(t, format)
			commit := strings.TrimSpace(
				string(git(t, exec.CommandContext(t.Context(), "git", "rev-parse", "HEAD"), dir)),
			)
			packer := exec.CommandContext(
				t.Context(),
				"git",
				"pack-objects",
				"--revs",
				"--stdout",
				"-q",
				"--delta-base-offset",
			)
			packer.Stdin = strings.NewReader(commit + "\n")
			pack := git(t, packer, dir)

			// The checkout of git itself, with the umask of the modes.
			other := filepath.Join(dir, "clone")
			git(t, exec.CommandContext(t.Context(), "git", "-c", "core.sharedRepository=0644", "clone", "-q",
				"--no-local", ".", "clone"), dir)

			if err := os.RemoveAll(filepath.Join(other, ".git")); err != nil {
				t.Fatalf("remove .git: %v", err)
			}

			to := newTarget(t)

			_, err := checkout.Write(
				t.Context(),
				input(t, sourceOf(commit, format, pack), bytes.NewReader(pack)),
				to.root,
				checkout.DefaultLimits(),
			)
			if err != nil {
				t.Fatalf("Write: %v", err)
			}

			got, want := files(t, to.path), files(t, other)
			if !maps.Equal(got, want) {
				t.Errorf("files = %q, want %q", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
			}

			if len(got) != 13 {
				t.Errorf("%d entries, want 13: %q", len(got), slices.Sorted(maps.Keys(got)))
			}
		})
	}
}

func TestHostilePackHash(t *testing.T) {
	t.Parallel()

	p := newPacker(t)
	commit := p.commit(p.tree(item{"100644", "f", p.blob("x")}))
	pack := p.pack()
	good := sourceOf(commit, gitpack.SHA256, pack)

	low := checkout.DefaultLimits()
	low.Pack = good.PackSize

	for name, tc := range map[string]struct {
		change func(s *checkout.Source)
		data   []byte
		want   error
	}{
		"good":           {func(*checkout.Source) {}, pack, nil},
		"another hash":   {func(s *checkout.Source) { s.PackSHA256 = strings.Repeat("0", 64) }, pack, checkout.ErrCorrupt},
		"no hash":        {func(s *checkout.Source) { s.PackSHA256 = "" }, pack, checkout.ErrCorrupt},
		"a longer pack":  {func(*checkout.Source) {}, append(bytes.Clone(pack), 0), checkout.ErrCorrupt},
		"a shorter pack": {func(*checkout.Source) {}, pack[:len(pack)-1], checkout.ErrCorrupt},
		"negative size":  {func(s *checkout.Source) { s.PackSize = -1 }, nil, checkout.ErrCorrupt},
		"above the limit": {
			func(s *checkout.Source) { s.PackSize++ }, append(bytes.Clone(pack), 0), checkout.ErrTooLarge,
		},
		"unknown format": {func(s *checkout.Source) { s.Format = "md5" }, pack, checkout.ErrCorrupt},
		"no commit":      {func(s *checkout.Source) { s.Commit = "" }, pack, checkout.ErrCorrupt},
	} {
		s := good
		tc.change(&s)

		to := newTarget(t)

		_, err := checkout.Write(t.Context(), input(t, s, bytes.NewReader(tc.data)), to.root, low)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: Write = %v, want %v", name, err, tc.want)
		}

		if got := files(t, to.path); tc.want != nil && len(got) != 0 {
			t.Errorf("%s: Write made %v", name, got)
		}
	}
}

// refusal is an error of Write that names text and makes no file.
type refusal struct {
	name string
	want error
	text string
}

func (r refusal) check(t *testing.T, p *packer, commit string, l checkout.Limits) {
	t.Helper()

	got, err := write(t, p, commit, l)
	if !errors.Is(err, r.want) || !strings.Contains(fmt.Sprint(err), r.text) {
		t.Errorf("%s: Write = %v, want %v with %q", r.name, err, r.want, r.text)
	}

	if len(got) != 0 {
		t.Errorf("%s: Write made %v", r.name, got)
	}
}

func TestMissingObject(t *testing.T) {
	t.Parallel()

	missing := strings.Repeat("ab", 32)

	for name, tc := range map[string]struct {
		commit func(p *packer) string
		text   string
	}{
		"no commit":                {func(*packer) string { return missing }, missing},
		"a tree as the commit":     {func(p *packer) string { return p.tree() }, "is a tree"},
		"a commit with no tree":    {func(p *packer) string { return p.add(gitpack.Commit, "") }, "names no tree"},
		"a commit with other text": {func(p *packer) string { return p.add(gitpack.Commit, strings.Repeat("tree", 20)) }, "names no tree"},
		"a commit with another field": {
			func(p *packer) string { return p.add(gitpack.Commit, "TREE "+p.tree()+"\n") }, "names no tree",
		},
		"a commit with an empty tree ID": {
			func(p *packer) string { return p.add(gitpack.Commit, "tree \n") }, "names no tree",
		},
		"a commit with a long tree ID": {
			func(p *packer) string { return p.add(gitpack.Commit, "tree "+p.tree()+"0\n") }, "names no tree",
		},
		"no root tree":     {func(p *packer) string { return p.commit(missing) }, missing},
		"a blob as a tree": {func(p *packer) string { return p.commit(p.blob("x")) }, "is a blob"},
		"no directory": {
			func(p *packer) string { return p.commit(p.tree(item{"40000", "d", missing})) }, `"d"`,
		},
		"a blob as a directory": {
			func(p *packer) string { return p.commit(p.tree(item{"40000", "d", p.blob("")})) }, `"d"`,
		},
		"no file": {
			func(p *packer) string {
				return p.commit(p.tree(item{"40000", "d", p.tree(item{"100644", "f", missing})}))
			}, `"d/f"`,
		},
		"a tree as a file": {
			func(p *packer) string { return p.commit(p.tree(item{"100644", "f", p.tree()})) }, `"f"`,
		},
		"no link": {func(p *packer) string { return p.commit(p.tree(item{"120000", "l", missing})) }, `"l"`},
		"a tree as a link": {
			func(p *packer) string { return p.commit(p.tree(item{"120000", "l", p.tree()})) }, `"l"`,
		},
	} {
		p := newPacker(t)
		refusal{name, checkout.ErrCorrupt, tc.text}.check(t, p, tc.commit(p), checkout.DefaultLimits())
	}
}

func TestHostileTree(t *testing.T) {
	t.Parallel()

	for _, name := range []string{
		"", ".", "..", "a/b", "/a", "../a", ".git", ".GIT", ".Git", ".g\u200cit", "\ufeff.git", ".git\u206f",
		"git~1", "GIT~1", ".git.", ".git ", ".git :x", ".git . .", ".git::$INDEX_ALLOCATION", ".git:x", "git~1.", ".git\u200d.",
		".g\u200fit", ".g\u202ait", ".g\u202eit", ".g\u00adit", ".g\u034fit", ".g\ufe0fit", ".git\\config", "git~1\\x", "x\\.git\\config",
		"x\\.GIT :y",
	} {
		for _, mode := range []string{"100644", "120000", "40000", "160000"} {
			p := newPacker(t)
			id := p.blob("x")

			if mode == "40000" {
				id = p.tree()
			}

			commit := p.commit(p.tree(item{"100644", "first", p.blob("1")}, item{mode, name, id}))
			refusal{mode + " " + name, checkout.ErrCorrupt, "name"}.check(t, p, commit, checkout.DefaultLimits())
		}
	}

	for _, mode := range []string{"", "0", "100600", "100777", "104755", "60000", "20000", "010644", "100644x"} {
		p := newPacker(t)
		commit := p.commit(p.tree(item{mode, "f", p.blob("x")}))
		refusal{"mode " + mode, checkout.ErrCorrupt, "mode"}.check(t, p, commit, checkout.DefaultLimits())
	}

	p := newPacker(t)
	blob, tree := p.blob("x"), p.tree()
	commit := p.commit(p.tree(item{"100644", "f", blob}, item{"40000", "f", tree}))
	refusal{"a double name", checkout.ErrCorrupt, `"f"`}.check(t, p, commit, checkout.DefaultLimits())

	text := treeText(t, item{"100644", "f", blob})
	for _, end := range []int{3, 7, 8, len(text) - 1} {
		p := newPacker(t)
		p.blob("x")
		commit := p.commit(p.add(gitpack.Tree, text[:end]))
		refusal{"a cut tree", checkout.ErrCorrupt, "broken"}.check(t, p, commit, checkout.DefaultLimits())
	}
}

// TestAllowedNames proves that the rules refuse no name that only looks like a
// refused one, and that the modes of old commits work.
func TestAllowedNames(t *testing.T) {
	t.Parallel()

	p := newPacker(t)
	blob := p.blob("x")
	names := []string{".gitignore", ".github", "git", "git~2", "...", "..a", ".git-x", "a:b", "a b ", "\xff", "a\\b"}
	items := make([]item, 0, len(names)+2)

	for _, name := range names {
		items = append(items, item{"100664", name, blob})
	}

	items = append(items, item{"040000", "old", p.tree()}, item{"120000", "link", p.blob("./a//../b")})
	items[len(items)-1].id = p.blob(".//old/./")

	got, err := write(t, p, p.commit(p.tree(items...)), checkout.DefaultLimits())
	if err != nil {
		t.Fatalf("Write: %v", err)
	}

	for _, name := range names {
		if got[name] != "-rw-r--r-- x" {
			t.Errorf("%q = %q, want the file", name, got[name])
		}
	}

	if got["old"] != "drwxr-xr-x " || got["link"] != "link .//old/./" {
		t.Errorf("old = %q, link = %q", got["old"], got["link"])
	}
}

func TestHostileLink(t *testing.T) {
	t.Parallel()

	// Each link is at a/b/l, so it has two parent directories.
	link := func(p *packer, to string) string {
		return p.commit(p.tree(item{"40000", "a", p.tree(item{"40000", "b", p.tree(item{"120000", "l", p.blob(to)})})}))
	}

	for _, to := range []string{
		"", "/", "/etc/passwd", "//x", "../../..", "../../../x", "./../../../x", "..//.././../x", "x/..", "x/../y",
		"../x/../y", "x\x00", "\x00", "../../../",
	} {
		p := newPacker(t)
		refusal{to, checkout.ErrCorrupt, `"a/b/l"`}.check(t, p, link(p, to), checkout.DefaultLimits())
	}

	for _, to := range []string{"x", "../..", "../../x/y", "..", "...", "..x/y", "l"} {
		p := newPacker(t)

		got, err := write(t, p, link(p, to), checkout.DefaultLimits())
		if err != nil || got["a/b/l"] != "link "+to {
			t.Errorf("target %q: Write = %v, link %q", to, err, got["a/b/l"])
		}
	}

	// The two links leave the directory only together.
	p := newPacker(t)
	inner := p.tree(item{"40000", "b", p.tree(item{"120000", "up", p.blob("../..")})})
	commit := p.commit(p.tree(item{"40000", "a", inner}, item{"120000", "out", p.blob("a/b/up/../x")}))
	refusal{"a chain", checkout.ErrCorrupt, `"out"`}.check(t, p, commit, checkout.DefaultLimits())
}

// limits returns the default limits with one change.
func limits(change func(l *checkout.Limits, less int), less int) checkout.Limits {
	l := checkout.DefaultLimits()
	change(&l, less)

	return l
}

func TestWalkLimits(t *testing.T) {
	t.Parallel()

	// Ten trees that each name the next one ten times: 10 objects, and more than
	// 10^10 entries.
	bomb := newPacker(t)
	id := bomb.tree()

	for range 10 {
		items := make([]item, 10)
		for i := range items {
			items[i] = item{"40000", string(rune('a' + i)), id}
		}

		id = bomb.tree(items...)
	}

	low := checkout.DefaultLimits()
	low.Entries = 5000
	refusal{"a tree that repeats itself", checkout.ErrTooLarge, "5000"}.check(t, bomb, bomb.commit(id), low)

	p := newPacker(t)
	files := p.tree(
		item{"100644", "a", p.blob("12345")},
		item{"100644", "b", p.blob("67890")},
		item{"120000", "l", p.blob("a")},
	)
	commit := p.commit(files)
	treeSize := int64(len(treeText(t,
		item{"100644", "a", files}, item{"100644", "b", files}, item{"120000", "l", files})))

	for name, tc := range map[string]struct {
		change func(l *checkout.Limits, less int)
		text   string
	}{
		"entries": {func(l *checkout.Limits, less int) { l.Entries = 3 - less }, "2 files"},
		"tree":    {func(l *checkout.Limits, less int) { l.Tree = treeSize - int64(less) }, "the limit is"},
		"objects": {func(l *checkout.Limits, less int) { l.Objects = 5 - less }, "4"},
	} {
		if _, err := write(t, p, commit, limits(tc.change, 0)); err != nil {
			t.Errorf("%s: Write at the limit = %v", name, err)
		}

		refusal{name, checkout.ErrTooLarge, tc.text}.check(t, p, commit, limits(tc.change, 1))
	}
}

// TestFileBytesLimit has one blob with many names, so that the sum of the
// objects is far below the sum of the files.
func TestFileBytesLimit(t *testing.T) {
	t.Parallel()

	p := newPacker(t)
	blob := p.blob(strings.Repeat("x", 1000))
	commit := p.commit(p.tree(
		item{"100644", "a", blob}, item{"100644", "b", blob}, item{"100755", "c", blob},
		item{"120000", "l", p.blob("a")},
	))

	bytesLimit := func(l *checkout.Limits, less int) { l.Bytes = 3001 - int64(less) }

	if _, err := write(t, p, commit, limits(bytesLimit, 0)); err != nil {
		t.Errorf("Write at the limit = %v", err)
	}

	refusal{"bytes", checkout.ErrTooLarge, "the files of the commit"}.check(t, p, commit, limits(bytesLimit, 1))
}

func TestLengthLimits(t *testing.T) {
	t.Parallel()

	name := strings.Repeat("n", 255)
	commit := func(p *packer, name string, up int, last string) string {
		id := p.tree(item{"100644", last, p.blob("x")})
		for range up {
			id = p.tree(item{"40000", name, id})
		}

		return p.commit(id)
	}

	p := newPacker(t)
	if _, err := write(t, p, commit(p, name, 1, name), checkout.DefaultLimits()); err != nil {
		t.Errorf("Write of a name of 255 bytes = %v", err)
	}

	p = newPacker(t)
	refusal{"name", checkout.ErrTooLarge, "255"}.check(t, p, commit(p, "d", 1, name+"n"), checkout.DefaultLimits())

	// 16 directories with 256 bytes each, with the slash.
	p = newPacker(t)
	refusal{"path", checkout.ErrTooLarge, "4096"}.check(t, p, commit(p, name, 16, "f"), checkout.DefaultLimits())

	// 17 names of 240 bytes and 16 slashes are 4096 bytes. The write opens each
	// directory alone, so the limit of the system for a path does not count.
	p = newPacker(t)
	long := commit(p, name[:240], 16, name[:240])
	pack := p.pack()

	_, err := checkout.Write(t.Context(), input(t, sourceOf(long, gitpack.SHA256, pack), bytes.NewReader(pack)),
		newTarget(t).root, checkout.DefaultLimits())
	if err != nil {
		t.Errorf("Write of a path of 4096 bytes = %v", err)
	}

	p = newPacker(t)
	refusal{"path + 1", checkout.ErrTooLarge, "4096"}.check(
		t, p, commit(p, name[:240], 16, name[:241]), checkout.DefaultLimits(),
	)

	// The error of a long path has the name of the file too.
	p = newPacker(t)
	last := p.tree(item{"100644", "bad.tf", strings.Repeat("ab", 32)})
	missing := p.commit(p.tree(item{"40000", name[:240], last}))
	refusal{"long path", checkout.ErrCorrupt, "/bad.tf"}.check(t, p, missing, checkout.DefaultLimits())

	p = newPacker(t)
	if _, err = write(t, p, commit(p, "d", 128, "f"), checkout.DefaultLimits()); err != nil {
		t.Errorf("Write of a file in 128 directories = %v", err)
	}

	p = newPacker(t)
	refusal{"depth", checkout.ErrTooLarge, "128 directories"}.check(
		t, p, commit(p, "d", 129, "f"), checkout.DefaultLimits(),
	)

	p = newPacker(t)
	target := strings.Repeat("t/", 2047) + "t"

	got, err := write(t, p, p.commit(p.tree(item{"120000", "l", p.blob(target)})), checkout.DefaultLimits())
	if err != nil || got["l"] != "link "+target {
		t.Errorf("Write of a target of 4095 bytes = %v", err)
	}

	p = newPacker(t)
	refusal{
		"target",
		checkout.ErrTooLarge,
		"4095",
	}.check(
		t,
		p,
		p.commit(p.tree(item{"120000", "l", p.blob(target + "/")})),
		checkout.DefaultLimits(),
	)
}

// TestObjectBytesLimits has objects that no tree names, so only the limits of the
// pack count them.
func TestObjectBytesLimits(t *testing.T) {
	t.Parallel()

	p := newPacker(t)
	base := p.blob("base")
	p.delta(gitpack.Blob, base, "base", strings.Repeat("y", 5000))
	commit := p.commit(p.tree(item{"100644", "f", base}))

	enough := limits(func(l *checkout.Limits, _ int) { l.Bytes, l.Delta = 20_000, 6000 }, 0)
	if _, err := write(t, p, commit, enough); err != nil {
		t.Errorf("Write below the limits = %v", err)
	}

	for name, change := range map[string]func(l *checkout.Limits, _ int){
		"all objects": func(l *checkout.Limits, _ int) { l.Bytes = 4000 },
		"a delta":     func(l *checkout.Limits, _ int) { l.Delta = 4999 },
	} {
		refusal{name, checkout.ErrTooLarge, ""}.check(t, p, commit, limits(change, 0))
	}
}

// brokenSpool calls do at one read of the spool. A result of do that is not nil
// is the error of the read.
type brokenSpool struct {
	*os.File

	after int
	do    func(p []byte) error
}

func (b *brokenSpool) ReadAt(p []byte, off int64) (int, error) {
	n, err := b.File.ReadAt(p, off)

	b.after--
	if b.after == 0 {
		if doErr := b.do(p[:n]); doErr != nil {
			return 0, doErr
		}
	}

	if err != nil && !errors.Is(err, io.EOF) {
		return n, fmt.Errorf("a read of the test: %w", err)
	}

	return n, eof(err)
}

var errDisk error = &os.PathError{Op: "read", Path: "/work/spool", Err: syscall.EIO}

// TestSpoolErrors has a commit whose objects are all in the spool. It stops the
// context, gives a disk error and changes the content at each read of the spool.
func TestSpoolErrors(t *testing.T) {
	t.Parallel()

	p := newPacker(t)
	made := func(typ gitpack.Type, content string) string {
		base := p.add(typ, "a base for "+content[:1])

		return p.delta(typ, base, "a base for "+content[:1], content)
	}
	commit := made(gitpack.Commit, "tree "+made(gitpack.Tree, treeText(t,
		item{"100644", "f", made(gitpack.Blob, strings.Repeat("x", 100_000))},
		item{"40000", "d", made(gitpack.Tree, treeText(t, item{"120000", "l", made(gitpack.Blob, "f")}))},
	))+"\n"+strings.Repeat("a message\n", 1000))
	pack := p.pack()

	src := sourceOf(commit, gitpack.SHA256, pack)

	for name, want := range map[string]error{
		"a cancel": context.Canceled, "a disk error": errDisk, "a change": checkout.ErrCorrupt,
	} {
		for after := 1; ; after++ {
			ctx, cancel := context.WithCancel(t.Context())
			broken := &brokenSpool{File: spool(t), after: after, do: breakRead(want, cancel)}
			_, err := checkout.Write(ctx, checkout.Input{Source: src, Pack: bytes.NewReader(pack), Spool: broken},
				newTarget(t).root, checkout.DefaultLimits())

			cancel()

			if broken.after > 0 {
				if err != nil || after < 7 {
					t.Errorf("%s: Write with %d reads = %v, want nil after more reads", name, after, err)
				}

				break
			}

			checkSpoolError(t, fmt.Sprintf("%s at read %d of the spool", name, after), err, want)

			if errors.Is(want, context.Canceled) && broken.after != 0 {
				t.Errorf("%d reads of the spool after the cancel at read %d", -broken.after, after)
			}
		}
	}
}

// breakRead returns what makes a read of the spool end the work with want.
func breakRead(want error, cancel func()) func(p []byte) error {
	return func(p []byte) error {
		switch {
		case errors.Is(want, context.Canceled):
			cancel()

			return nil
		case errors.Is(want, errDisk):
			return errDisk
		default:
			p[len(p)-1] ^= 1

			return nil
		}
	}
}

func checkSpoolError(t *testing.T, name string, err, want error) {
	t.Helper()

	if err == nil && errors.Is(want, context.Canceled) {
		// The context ended in the last read, and the files are complete.
		return
	}

	if errors.Is(want, errDisk) && !strings.Contains(fmt.Sprint(err), "read the pack or the spool") {
		t.Errorf("%s: Write = %v, want the text of a read", name, err)
	}

	if !errors.Is(err, want) || errors.Is(err, checkout.ErrCorrupt) != errors.Is(want, checkout.ErrCorrupt) {
		t.Errorf("%s: Write = %v, want %v", name, err, want)
	}
}

// TestShortSize has a hash that is correct for the pack, and a size that is not.
func TestShortSize(t *testing.T) {
	t.Parallel()

	p := newPacker(t)
	commit := p.commit(p.tree())
	pack := p.pack()
	s := sourceOf(commit, gitpack.SHA256, pack)
	s.PackSize--

	_, err := checkout.Write(
		t.Context(),
		input(t, s, bytes.NewReader(pack)),
		newTarget(t).root,
		checkout.DefaultLimits(),
	)
	if !errors.Is(err, checkout.ErrCorrupt) || !strings.Contains(fmt.Sprint(err), "that the server recorded") {
		t.Errorf("Write = %v, want ErrCorrupt for the size", err)
	}
}

func TestDirectoryNotEmpty(t *testing.T) {
	t.Parallel()

	p := newPacker(t)
	commit := p.commit(p.tree(item{"100644", "f", p.blob("x")}))
	pack := p.pack()
	to := newTarget(t)

	if err := os.Symlink("/", filepath.Join(to.path, "there")); err != nil {
		t.Fatalf("make a link: %v", err)
	}

	_, err := checkout.Write(
		t.Context(),
		input(t, sourceOf(commit, gitpack.SHA256, pack), bytes.NewReader(pack)),
		to.root,
		checkout.DefaultLimits(),
	)
	if !errors.Is(err, checkout.ErrNotEmpty) {
		t.Errorf("Write to a directory with an entry = %v, want ErrNotEmpty", err)
	}

	if got := files(t, to.path); len(got) != 1 {
		t.Errorf("Write made %v", got)
	}
}

// eof returns io.EOF as it is, because the reader compares it with ==.
func eof(err error) error {
	if err == nil {
		return nil
	}

	return io.EOF
}

// changed gives other bytes after some reads of the pack, or stops the context.
type changed struct {
	*bytes.Reader

	after int
	do    func()
}

func (c *changed) ReadAt(p []byte, off int64) (int, error) {
	c.after--
	if c.after == 0 {
		c.do()
	}

	n, err := c.Reader.ReadAt(p, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return n, fmt.Errorf("a read of the test: %w", err)
	}

	return n, eof(err)
}

// TestCancelStops stops the context at each read of the pack, so also in the
// hash, in the check, in the walk and in the write.
func TestCancelStops(t *testing.T) {
	t.Parallel()

	p := newPacker(t)
	commit := p.commit(p.tree(
		item{"100644", "f", p.blob("x")}, item{"40000", "d", p.tree(item{"100644", "g", p.blob("y")})},
	))
	pack := p.pack()

	for after := 1; ; after++ {
		ctx, cancel := context.WithCancel(t.Context())
		data := &changed{Reader: bytes.NewReader(pack), after: after, do: cancel}

		_, err := checkout.Write(ctx, input(t, sourceOf(commit, gitpack.SHA256, pack), data), newTarget(t).root,
			checkout.DefaultLimits())

		cancel()

		if data.after > 0 {
			if err != nil || after < 6 {
				t.Errorf("Write with %d reads = %v, want nil after more reads", after, err)
			}

			return
		}

		if data.after != 0 {
			t.Errorf("%d reads after the cancel at read %d, want none", -data.after, after)
		}

		if err != nil && (!errors.Is(err, context.Canceled) || errors.Is(err, checkout.ErrCorrupt)) {
			t.Errorf("Write with a cancel at read %d = %v, want context.Canceled", after, err)
		}
	}
}

// atOffset calls do at a read that starts at the byte offset.
type atOffset struct {
	*bytes.Reader

	offset int64
	do     func()
}

func (a *atOffset) ReadAt(p []byte, off int64) (int, error) {
	if off == a.offset {
		a.do()
	}

	n, err := a.Reader.ReadAt(p, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return n, fmt.Errorf("a read of the test: %w", err)
	}

	return n, eof(err)
}

// TestPlanMemory has a small commit whose paths and link targets are 80 MB
// together. The plan must not hold them.
func TestPlanMemory(t *testing.T) {
	t.Parallel()

	if !alone(t) {
		return
	}

	p := newPacker(t)
	target := p.blob(strings.Repeat("t/", 2047))
	links, dirs := make([]item, 100), make([]item, 101)

	for i := range links {
		links[i] = item{"120000", "l" + strconv.Itoa(i), target}
	}

	full := p.tree(links...)
	for i := range dirs[:100] {
		dirs[i] = item{"40000", "d" + strconv.Itoa(i), full}
	}

	// The walk reads this tree after all links are in the plan. Its missing file
	// ends the work. The header of the entry has 2 bytes.
	last := int64(12 + p.body.Len() + 2)
	dirs[100] = item{"40000", "z", p.tree(item{"100644", "f", full})}
	id := p.tree(dirs...)

	for range 15 {
		id = p.tree(item{"40000", strings.Repeat("n", 250), id})
	}

	commit := p.commit(id)
	pack := p.pack()

	var before, during runtime.MemStats

	data := &atOffset{Reader: bytes.NewReader(pack), offset: last, do: func() {
		debug.FreeOSMemory()
		runtime.ReadMemStats(&during)
	}}

	debug.FreeOSMemory()
	runtime.ReadMemStats(&before)

	_, err := checkout.Write(t.Context(), input(t, sourceOf(commit, gitpack.SHA256, pack), data), newTarget(t).root,
		checkout.DefaultLimits())
	if !errors.Is(err, checkout.ErrCorrupt) || during.HeapAlloc == 0 {
		t.Fatalf("Write = %v, want ErrCorrupt after the measurement", err)
	}

	if during.HeapAlloc > before.HeapAlloc+16<<20 {
		t.Errorf("the plan of 10,000 links holds %d bytes", during.HeapAlloc-before.HeapAlloc)
	}
}

// TestModes proves that the umask of the process does not change a mode.
func TestModes(t *testing.T) {
	t.Parallel()

	if !alone(t) {
		return
	}

	p := newPacker(t)
	blob := p.blob("x")
	commit := p.commit(p.tree(
		item{"100644", "f", blob}, item{"100755", "x", blob}, item{"40000", "d", p.tree()},
		item{"160000", "m", strings.Repeat("ab", 32)},
	))

	defer syscall.Umask(syscall.Umask(0o077))

	got, err := write(t, p, commit, checkout.DefaultLimits())
	want := map[string]string{"f": "-rw-r--r-- x", "x": "-rwxr-xr-x x", "d": "drwxr-xr-x ", "m": "drwxr-xr-x "}

	if err != nil || !maps.Equal(got, want) {
		t.Errorf("Write = %v, %q, want %q", err, got, want)
	}
}

// otherTree is a spool that gives the ID to in place of the ID from.
type otherTree struct {
	*os.File

	from, to string
}

func (o *otherTree) ReadAt(p []byte, off int64) (int, error) {
	n, err := o.File.ReadAt(p, off)
	copy(p, bytes.Replace(p[:n], []byte(o.from), []byte(o.to), 1))

	if err != nil && !errors.Is(err, io.EOF) {
		return n, fmt.Errorf("a read of the test: %w", err)
	}

	return n, eof(err)
}

// TestCommitChangesAfterRead gives a commit that names another tree of the pack,
// after the reader computed its ID.
func TestCommitChangesAfterRead(t *testing.T) {
	t.Parallel()

	p := newPacker(t)
	good, other := p.tree(item{"100644", "good", p.blob("x")}), p.tree(item{"100644", "other", p.blob("y")})
	commit := p.delta(gitpack.Commit, p.add(gitpack.Commit, "base"), "base",
		"tree "+good+"\n"+strings.Repeat("a message\n", 10_000))
	pack := p.pack()
	to := newTarget(t)

	_, err := checkout.Write(t.Context(), checkout.Input{
		Source: sourceOf(commit, gitpack.SHA256, pack), Pack: bytes.NewReader(pack),
		Spool: &otherTree{File: spool(t), from: good, to: other},
	}, to.root, checkout.DefaultLimits())
	if !errors.Is(err, checkout.ErrCorrupt) {
		t.Errorf("Write = %v, want ErrCorrupt", err)
	}

	if got := files(t, to.path); len(got) != 0 {
		t.Errorf("Write made %v", got)
	}
}

// TestMissingContent proves that the checkout names each submodule and each Git LFS file
// whose content the pack does not have, with a limit and with no control character.
func TestMissingContent(t *testing.T) {
	t.Parallel()

	const pointer = "version https://git-lfs.github.com/spec/v1\noid sha256:00\nsize 1\n"

	many, manyLines := map[string]string{}, make([]string, 0, 52)
	manyLines = append(manyLines, "0 submodule(s) and 60 Git LFS file(s)")

	for i := range 60 {
		many[fmt.Sprintf("f%02d", i)] = pointer
	}

	for i := range 50 {
		manyLines = append(manyLines, fmt.Sprintf(`no content: Git LFS file "f%02d"`, i))
	}

	for _, tc := range []struct {
		modules []string
		files   map[string]string
		want    []string
	}{
		{nil, map[string]string{"a": "x", "b": "version https://git-lfs.github.com/spec/v2\n", "c": "a\n" + pointer}, nil},
		{
			[]string{"a\nb"},
			map[string]string{"c": pointer},
			[]string{"1 submodule(s) and 1 Git LFS file(s)", `submodule "a\nb"`, `Git LFS file "c"`},
		},
		{nil, many, append(manyLines, "no content: 10 more")},
	} {
		p := newPacker(t)
		items := make([]item, 0, len(tc.modules)+len(tc.files))

		for _, name := range tc.modules {
			items = append(items, item{"160000", name, strings.Repeat("ab", 32)})
		}

		for _, name := range slices.Sorted(maps.Keys(tc.files)) {
			items = append(items, item{"100644", name, p.blob(tc.files[name])})
		}

		commit := p.commit(p.tree(items...))
		pack := p.pack()
		in := input(t, sourceOf(commit, gitpack.SHA256, pack), bytes.NewReader(pack))

		got, err := checkout.Write(t.Context(), in, newTarget(t).root, checkout.DefaultLimits())
		if err != nil || !slices.EqualFunc(got, tc.want, strings.Contains) {
			t.Errorf("Write(%q) = %q, %v; want %q", tc.modules, got, err, tc.want)
		}
	}
}

// TestLongestNotes proves that a commit cannot make the lines so long that the launcher
// refuses the answer of the step child.
func TestLongestNotes(t *testing.T) {
	t.Parallel()

	for _, char := range []string{"<", "\x01", "\\", `"`, "\xff", "\u202e"} {
		p := newPacker(t)
		items := make([]item, 0, 60)

		for i := range 60 {
			name := fmt.Sprintf("%02d%s", i, strings.Repeat(char, 240/len(char)))
			items = append(items, item{"160000", name, strings.Repeat("ab", 32)})
		}

		commit := p.commit(p.tree(items...))
		pack := p.pack()
		in := input(t, sourceOf(commit, gitpack.SHA256, pack), bytes.NewReader(pack))

		notes, err := checkout.Write(t.Context(), in, newTarget(t).root, checkout.DefaultLimits())
		if err != nil || len(notes) != checkout.MaxNotes {
			t.Fatalf("Write with names of %q = %d lines, %v", char, len(notes), err)
		}

		raw, err := json.Marshal(stepchild.CheckoutResult(notes, nil))
		if err != nil {
			t.Fatal(err)
		}

		got, err := stepchild.ReadCheckoutAnswer(raw)
		if err != nil || !slices.Equal(got.Notes, notes) {
			t.Errorf("the answer with names of %q has %d bytes: %v", char, len(raw), err)
		}
	}
}
