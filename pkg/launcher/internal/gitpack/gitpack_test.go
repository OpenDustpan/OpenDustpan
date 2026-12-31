package gitpack_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/testchild"
	"opendustpan.org/opendustpan/pkg/launcher/internal/gitpack"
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

// repository makes a repository with several versions of a large file, so that
// git makes chains of deltas, and returns its directory.
func repository(t *testing.T, format gitpack.Format) string {
	t.Helper()

	dir := t.TempDir()
	start := exec.CommandContext(t.Context(), "git", "init", "-q", "-b", "main")
	start.Env = []string{"GIT_DEFAULT_HASH=" + string(format)}
	git(t, start, dir)

	for version := range 6 {
		var text strings.Builder
		for line := range 3000 {
			if line == version*400 {
				fmt.Fprintf(&text, "changed in version %d\n", version)
			}

			fmt.Fprintf(&text, "line %d of the file\n", line)
		}

		for name, body := range map[string]string{
			"main.tf": text.String(), "empty": "", fmt.Sprintf("modules/m%d/x.tf", version): "x",
		} {
			file := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
				t.Fatalf("make a directory: %v", err)
			}

			if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
				t.Fatalf("write a file: %v", err)
			}
		}

		git(t, exec.CommandContext(t.Context(), "git", "add", "main.tf", "empty", "modules"), dir)
		git(t, exec.CommandContext(t.Context(), "git", "commit", "-q", "-m", "a version"), dir)
	}

	git(t, exec.CommandContext(t.Context(), "git", "tag", "-a", "-m", "a tag", "v1"), dir)

	return dir
}

func typeOf(t *testing.T, name string) gitpack.Type {
	t.Helper()

	for _, typ := range []gitpack.Type{gitpack.Commit, gitpack.Tree, gitpack.Blob, gitpack.Tag} {
		if typ.String() == name {
			return typ
		}
	}

	t.Fatalf("unknown type %q", name)

	return 0
}

// checkObjects compares each object of the repository dir with the content in p.
func checkObjects(t *testing.T, dir string, p *gitpack.Pack) {
	t.Helper()

	out := bufio.NewReader(
		bytes.NewReader(git(t, exec.CommandContext(t.Context(), "git", "cat-file", "--batch-all-objects",
			"--batch"), dir)),
	)

	for objects := 0; ; objects++ {
		var (
			id, typ string
			size    int
		)

		// Each object is a line with its ID, type and size, its content, and a line
		// feed.
		if _, err := fmt.Fscanf(out, "%s %s %d\n", &id, &typ, &size); err != nil {
			if !errors.Is(err, io.EOF) || objects < 20 {
				t.Errorf("git lists %d objects and then %v, want at least 20 and the end", objects, err)
			}

			return
		}

		want := make([]byte, size+1)
		if _, err := io.ReadFull(out, want); err != nil {
			t.Fatalf("read the object %s of git: %v", id, err)
		}

		if got := content(t, p, id, typeOf(t, typ)); got != string(want[:size]) {
			t.Errorf("%s %s has %d bytes, want the %d bytes of git", typ, id, len(got), size)
		}
	}
}

func TestReadFromGit(t *testing.T) {
	t.Parallel()

	for _, format := range []gitpack.Format{gitpack.SHA1, gitpack.SHA256} {
		for name, cmd := range map[string]*exec.Cmd{
			"offset deltas": exec.CommandContext(t.Context(), "git", "pack-objects", "--stdout", "--all", "--window=50", "-q",
				"--delta-base-offset"),
			"reference deltas": exec.CommandContext(t.Context(), "git", "pack-objects", "--stdout", "--all", "--window=50",
				"-q", "--no-delta-base-offset"),
			"no deltas": exec.CommandContext(t.Context(), "git", "pack-objects", "--stdout", "--all", "--window=50", "-q",
				"--depth=0"),
		} {
			t.Run(string(format)+" "+name, func(t *testing.T) {
				t.Parallel()

				dir := repository(t, format)
				raw := git(t, cmd, dir)

				p, err := gitpack.Read(
					t.Context(),
					gitpack.Input{Data: bytes.NewReader(raw), Size: int64(len(raw)), Format: format},
					spool(t),
					wide(),
				)
				if err != nil {
					t.Fatalf("Read: %v", err)
				}

				checkObjects(t, dir, p)

				// The ID of an object in SHA-1 has the same first bytes as this one.
				long := strings.TrimSpace(
					string(git(t, exec.CommandContext(t.Context(), "git", "rev-parse", "HEAD"), dir)),
				) + strings.Repeat(
					"0",
					24,
				)
				if _, err = p.Open(long, gitpack.Commit); !errors.Is(err, gitpack.ErrCorrupt) {
					t.Errorf("Open of zeros after the ID = %v, want ErrCorrupt", err)
				}
			})
		}
	}
}

// TestDeltaOfDelta proves chains of both kinds in one pack, with a reference to
// a base that comes later in the pack.
func TestDeltaOfDelta(t *testing.T) {
	t.Parallel()

	appendTo := func(base int, text string) []byte {
		return join(number(base), number(base+len(text)), []byte{0x90}, number(base), number(len(text)), []byte(text))
	}

	raw := newBuilder(t).
		refDelta(blobID("base+1"), appendTo(6, "+2")).
		object(gitpack.Blob, "base").
		offsetDelta(1, appendTo(4, "+1")).
		offsetDelta(0, appendTo(8, "+3")).
		pack()

	p, err := read(t, raw, wide())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	for _, want := range []string{"base", "base+1", "base+1+2", "base+1+2+3"} {
		if got := content(t, p, blobID(want), gitpack.Blob); got != want {
			t.Errorf("content = %q, want %q", got, want)
		}
	}
}

// TestDefaultCopy proves the size of a copy with no size byte, 65,536 bytes.
func TestDefaultCopy(t *testing.T) {
	t.Parallel()

	base := strings.Repeat("0123456789abcdef", 4096) + "end"
	raw := newBuilder(t).object(gitpack.Blob, base).
		offsetDelta(0, join(number(len(base)), number(1<<16), []byte{0x80})).pack()

	p, err := read(t, raw, wide())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	if want := base[:1<<16]; content(t, p, blobID(want), gitpack.Blob) != want {
		t.Error("the copy has other content than the base")
	}
}

// TestDeltaSpool proves that a delta writes no more to the spool than its result
// size, so that a short list of copies cannot fill the disk.
func TestDeltaSpool(t *testing.T) {
	t.Parallel()

	base := strings.Repeat("x", 1<<16)
	many := bytes.Repeat([]byte{0x80}, 200)
	raw := newBuilder(t).object(gitpack.Blob, base).
		offsetDelta(0, join(number(len(base)), number(1<<16), many)).pack()
	file := spool(t)

	_, err := gitpack.Read(
		t.Context(),
		gitpack.Input{Data: bytes.NewReader(raw), Size: int64(len(raw)), Format: gitpack.SHA256},
		file,
		wide(),
	)
	if !errors.Is(err, gitpack.ErrCorrupt) {
		t.Errorf("Read = %v, want ErrCorrupt", err)
	}

	info, err := file.Stat()
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}

	if info.Size() > 1<<16 {
		t.Errorf("the spool has %d bytes, want at most %d", info.Size(), 1<<16)
	}
}

func TestHostilePack(t *testing.T) {
	t.Parallel()

	blob := func() *builder { return newBuilder(t).object(gitpack.Blob, "hello") }
	good := blob().pack()

	changed := bytes.Clone(good)
	changed[len(changed)-1] ^= 1

	checksum := deflate(t, []byte("hello"))
	checksum[len(checksum)-1] ^= 1

	for name, raw := range map[string][]byte{
		"empty":                    {},
		"only a trailer":           seal(nil),
		"another magic":            seal(append([]byte("KCAP"), blob().unsealed(2, 1)[4:]...)),
		"version 1":                seal(blob().unsealed(1, 1)),
		"version 4":                seal(blob().unsealed(4, 1)),
		"a count above the pack":   seal(blob().unsealed(2, 9000)),
		"a count above by one":     seal(blob().unsealed(2, 2)),
		"data after the objects":   seal(blob().unsealed(2, 0)),
		"one byte after":           seal(append(blob().unsealed(2, 1), 0)),
		"a changed trailer":        changed,
		"a trailer cut":            good[:len(good)-1],
		"type 0":                   newBuilder(t).object(0, "hello").pack(),
		"type 5":                   newBuilder(t).object(5, "hello").pack(),
		"a size below the content": newBuilder(t).raw(sizeHeader(gitpack.Blob, 4), deflate(t, []byte("hello"))).pack(),
		"a size above the content": newBuilder(t).raw(sizeHeader(gitpack.Blob, 6), deflate(t, []byte("hello"))).pack(),
		"a wrong checksum":         newBuilder(t).raw(sizeHeader(gitpack.Blob, 5), checksum).pack(),
		"no zlib stream":           newBuilder(t).raw(sizeHeader(gitpack.Blob, 5), []byte("hello, world")).pack(),
		"a size that never ends":   newBuilder(t).raw(bytes.Repeat([]byte{0xb0 | 0x80}, 40)).pack(),
		"a size with empty bytes":  newBuilder(t).raw([]byte{0xb5}, bytes.Repeat([]byte{0x80}, 20), []byte{0}, deflate(t, []byte("hello"))).pack(),
		// The highest bit is 2^64. Without it, the size is correct.
		"a size that overflows": newBuilder(t).raw([]byte{0xb5}, bytes.Repeat([]byte{0x80}, 8), []byte{0x10}, deflate(t, []byte("hello"))).pack(),
		"a size above 63 bits":  newBuilder(t).raw([]byte{0xb0}, bytes.Repeat([]byte{0xff}, 9), []byte{1}).pack(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if p, err := read(t, raw, wide()); !errors.Is(err, gitpack.ErrCorrupt) || p != nil {
				t.Errorf("Read = %v, want ErrCorrupt", err)
			}
		})
	}
}

func TestHostileDelta(t *testing.T) {
	t.Parallel()

	const base = "0123456789"

	id := blobID(base)
	// head has the sizes of a delta that makes n bytes from base.
	head := func(n int) []byte { return join(number(len(base)), number(n)) }
	ref := func(instructions ...[]byte) []byte {
		return newBuilder(t).object(gitpack.Blob, base).refDelta(id, join(instructions...)).pack()
	}
	copyAll := join(head(10), []byte{0x90, 10})

	// The distance from a delta to the blob before it.
	entryBytes := 1 + len(deflate(t, []byte(base)))

	correct := newBuilder(t).object(gitpack.Blob, base).distance(entryBytes, copyAll).pack()
	if _, err := read(t, correct, wide()); err != nil {
		t.Fatalf("Read with the correct distance: %v", err)
	}

	first, second := strings.Repeat("11", sha256.Size), strings.Repeat("22", sha256.Size)

	for name, raw := range map[string][]byte{
		"no sizes":                   ref(),
		"no result size":             ref(number(len(base))),
		"another base size":          ref(number(9), number(9), []byte{0x90, 9}),
		"a copy after the end":       ref(head(11), []byte{0x90, 11}),
		"a copy from after the end":  ref(head(1), []byte{0x91, 10, 1}),
		"a copy from far away":       ref(head(1), []byte{0x9f, 0xff, 0xff, 0xff, 0xff, 1}),
		"a copy of the default size": ref(head(10), []byte{0x80}),
		"a copy with no size byte":   ref(head(10), []byte{0x90}),
		"a result below its size":    ref(head(10), []byte{0x90, 9}),
		"a copy above the result":    ref(head(9), []byte{0x90, 10}),
		"an insert above the result": ref(head(2), []byte{3, 'a', 'b', 'c'}),
		"an insert that ends early":  ref(head(3), []byte{3, 'a', 'b'}),
		"the reserved instruction":   ref(head(10), []byte{0x90, 10, 0}),
		"a base that is not there":   newBuilder(t).object(gitpack.Blob, base).refDelta(first, copyAll).pack(),
		"a loop":                     newBuilder(t).refDelta(first, copyAll).refDelta(second, copyAll).pack(),
		"an offset before the pack":  newBuilder(t).object(gitpack.Blob, base).distance(4000, copyAll).pack(),
		"an offset into the header":  newBuilder(t).object(gitpack.Blob, base).distance(25, copyAll).pack(),
		"an offset inside an entry":  newBuilder(t).object(gitpack.Blob, base).distance(3, copyAll).pack(),
		"an offset of zero":          newBuilder(t).object(gitpack.Blob, base).distance(0, copyAll).pack(),
		"an offset above 64 bits": newBuilder(t).object(gitpack.Blob, base).
			bigDistance(new(big.Int).Add(new(big.Int).Lsh(big.NewInt(1), 64), big.NewInt(int64(entryBytes))), copyAll).pack(),
		"an offset that never ends":    newBuilder(t).raw([]byte{0x60}, bytes.Repeat([]byte{0xff}, 60)).pack(),
		"a reference that is too long": newBuilder(t).raw([]byte{0x70}, bytes.Repeat([]byte{1}, 10)).pack(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if p, err := read(t, raw, wide()); !errors.Is(err, gitpack.ErrCorrupt) || p != nil {
				t.Errorf("Read = %v, want ErrCorrupt", err)
			}
		})
	}
}

// atLimit checks that Read accepts raw with the limits l and refuses it with
// the limits below.
func atLimit(t *testing.T, raw []byte, l, below gitpack.Limits) {
	t.Helper()

	if _, err := read(t, raw, l); err != nil {
		t.Errorf("Read at the limit: %v", err)
	}

	if _, err := read(t, raw, below); !errors.Is(err, gitpack.ErrTooLarge) {
		t.Errorf("Read above the limit = %v, want ErrTooLarge", err)
	}
}

func TestObjectLimit(t *testing.T) {
	t.Parallel()

	raw := newBuilder(t).object(gitpack.Blob, "a").object(gitpack.Blob, "b").pack()
	l, below := wide(), wide()
	l.Objects, below.Objects = 2, 1
	atLimit(t, raw, l, below)
}

func TestInflatedLimit(t *testing.T) {
	t.Parallel()

	t.Run("objects", func(t *testing.T) {
		t.Parallel()

		zeros := strings.Repeat("\x00", 100_000)
		raw := newBuilder(t).object(gitpack.Blob, zeros).object(gitpack.Blob, zeros+"1").pack()
		l, below := wide(), wide()
		l.Inflated, below.Inflated = 200_001, 200_000
		atLimit(t, raw, l, below)
	})

	t.Run("results of deltas", func(t *testing.T) {
		t.Parallel()

		// 7 bytes of instructions copy the base 2 times.
		double := join(number(10), number(20), []byte{0x90, 10, 0x90, 10})
		raw := newBuilder(t).object(gitpack.Blob, "0123456789").offsetDelta(0, double).pack()
		l, below := wide(), wide()
		l.Inflated = int64(10 + len(double) + 20)
		below.Inflated = l.Inflated - 1
		atLimit(t, raw, l, below)
	})
}

func TestDeltaLimit(t *testing.T) {
	t.Parallel()

	grow := join(number(10), number(20), []byte{0x90, 10, 0x90, 10})
	shrink := join(number(20), number(1), []byte{1, 'x'})

	l, below := wide(), wide()
	l.Delta, below.Delta = 20, 19

	atLimit(t, newBuilder(t).object(gitpack.Blob, "0123456789").offsetDelta(0, grow).pack(), l, below)
	atLimit(t, newBuilder(t).object(gitpack.Blob, strings.Repeat("0123456789", 2)).offsetDelta(0, shrink).pack(),
		l, below)

	// An object that no delta names has no such limit.
	if _, err := read(t, newBuilder(t).object(gitpack.Blob, strings.Repeat("a", 100)).pack(), below); err != nil {
		t.Errorf("Read of a large object with no delta: %v", err)
	}
}

func TestFind(t *testing.T) {
	t.Parallel()

	p, err := read(t, newBuilder(t).object(gitpack.Blob, "hello").object(gitpack.Blob, "hello").pack(), wide())
	if err != nil {
		t.Fatalf("Read of a pack with one object two times: %v", err)
	}

	id := blobID("hello")

	for name, bad := range map[string]string{
		"another object": blobID("other"), "empty": "", "short": id[:63], "long": id + "0",
		"zeros after the ID": id + strings.Repeat("0", 64),
		"uppercase":          strings.ToUpper(id), "not hex": strings.Repeat("z", 64),
	} {
		if _, err := p.Open(bad, gitpack.Blob); !errors.Is(err, gitpack.ErrCorrupt) {
			t.Errorf("Open of %s = %v, want ErrCorrupt", name, err)
		}

		if _, err := p.Size(bad, gitpack.Blob); !errors.Is(err, gitpack.ErrCorrupt) {
			t.Errorf("Size of %s = %v, want ErrCorrupt", name, err)
		}
	}

	if _, err := p.Open(id, gitpack.Tree); !errors.Is(err, gitpack.ErrCorrupt) {
		t.Errorf("Open of a blob as a tree = %v, want ErrCorrupt", err)
	}
}

func TestUnknownFormat(t *testing.T) {
	t.Parallel()

	raw := newBuilder(t).pack()

	_, err := gitpack.Read(
		t.Context(),
		gitpack.Input{Data: bytes.NewReader(raw), Size: int64(len(raw)), Format: "md5"},
		spool(t),
		wide(),
	)
	if !errors.Is(err, gitpack.ErrFormat) {
		t.Errorf("Read = %v, want ErrFormat", err)
	}

	// A Pack that Read did not make has no format.
	var none gitpack.Pack

	id := strings.Repeat("ab", sha256.Size)

	if _, err = none.Size(id, gitpack.Blob); !errors.Is(err, gitpack.ErrFormat) {
		t.Errorf("Size of the zero Pack = %v, want ErrFormat", err)
	}

	if _, err = none.Open(id, gitpack.Blob); !errors.Is(err, gitpack.ErrFormat) {
		t.Errorf("Open of the zero Pack = %v, want ErrFormat", err)
	}
}

// brokenFile fails each read at or after the byte from.
type brokenFile struct {
	*bytes.Reader

	from int64
}

var errDisk = errors.New("disk error")

func (b brokenFile) ReadAt(p []byte, off int64) (int, error) {
	if off+int64(len(p)) > b.from {
		return 0, errDisk
	}

	n, err := b.Reader.ReadAt(p, off)

	return n, ioError(err)
}

// fullSpool refuses each write.
type fullSpool struct{ *bytes.Reader }

func (fullSpool) Write([]byte) (int, error) { return 0, errDisk }

// TestOtherErrors proves that an error of a file or of the context is not
// reported as a corrupt pack.
func TestOtherErrors(t *testing.T) {
	t.Parallel()

	raw := newBuilder(t).object(gitpack.Blob, "0123456789").
		offsetDelta(0, join(number(10), number(10), []byte{0x90, 10})).pack()
	size := int64(len(raw))

	_, err := gitpack.Read(
		t.Context(),
		gitpack.Input{Data: brokenFile{bytes.NewReader(raw), 20}, Size: size, Format: gitpack.SHA256},
		spool(t),
		wide(),
	)
	if !errors.Is(err, errDisk) || errors.Is(err, gitpack.ErrCorrupt) {
		t.Errorf("Read of a broken file = %v, want the error of the file", err)
	}

	_, err = gitpack.Read(
		t.Context(),
		gitpack.Input{Data: bytes.NewReader(raw), Size: size, Format: gitpack.SHA256},
		fullSpool{nil},
		wide(),
	)
	if !errors.Is(err, errDisk) || errors.Is(err, gitpack.ErrCorrupt) {
		t.Errorf("Read with a full spool = %v, want the error of the spool", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err = gitpack.Read(
		ctx,
		gitpack.Input{Data: bytes.NewReader(raw), Size: size, Format: gitpack.SHA256},
		spool(t),
		wide(),
	)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Read with a canceled context = %v, want context.Canceled", err)
	}
}

// TestChangeAfterRead proves the check of Open alone: the pack and the spool
// change after Read accepted them.
func TestChangeAfterRead(t *testing.T) {
	t.Parallel()

	const text = "0123456789"

	other := newBuilder(t).object(gitpack.Blob, "9876543210").pack()
	raw := newBuilder(t).object(gitpack.Blob, text).
		offsetDelta(0, join(number(10), number(11), []byte{0x90, 10, 1, 'x'})).pack()
	file := spool(t)

	p, err := gitpack.Read(
		t.Context(),
		gitpack.Input{Data: bytes.NewReader(raw), Size: int64(len(raw)), Format: gitpack.SHA256},
		file,
		wide(),
	)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	copy(raw[12:], other[12:len(other)-sha256.Size])

	if _, err = file.WriteAt([]byte("y"), 3); err != nil {
		t.Fatalf("change the spool: %v", err)
	}

	for _, id := range []string{blobID(text), blobID(text + "x")} {
		r, err := p.Open(id, gitpack.Blob)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}

		if _, err = io.ReadAll(r); !errors.Is(err, gitpack.ErrCorrupt) {
			t.Errorf("read of changed content = %v, want ErrCorrupt", err)
		}
	}
}
