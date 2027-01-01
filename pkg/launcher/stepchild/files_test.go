package stepchild_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// errUnpack is the error of a tree that fails in the middle.
var errUnpack = errors.New("the disk is full")

// tree writes files for a test, in place of the reader of the format.
type treeWriter struct {
	files map[string]string
	links map[string]string
	err   error
	// during runs before the first read of the tar file.
	during func()
	// got is the file set of the last call.
	got *stepchild.FileSet
	tar string
}

func newTree(files map[string]string) *treeWriter {
	return &treeWriter{files: files, links: nil, err: nil, during: func() {}, got: nil, tar: ""}
}

// Unpack implements stepchild.FileSetUnpacker.
func (w *treeWriter) Unpack(set *stepchild.FileSet, tar io.ReadSeeker, root *os.Root) error {
	w.during()

	w.got = set

	raw, err := io.ReadAll(tar)
	if err != nil {
		return fmt.Errorf("read the tar file: %w", err)
	}

	w.tar = string(raw)

	for name, body := range w.files {
		err = errors.Join(err, root.MkdirAll(filepath.Dir(name), 0o700), root.WriteFile(name, []byte(body), 0o600))
	}

	for name, target := range w.links {
		err = errors.Join(err, root.Symlink(target, name))
	}

	return errors.Join(err, w.err)
}

// partFiles returns the files of the descriptors 3 and 4.
func partFiles(t *testing.T) map[uintptr]*os.File {
	t.Helper()

	files := map[uintptr]*os.File{}

	for fd, body := range map[uintptr]string{3: "manifest", 4: "tar"} {
		name := filepath.Join(t.TempDir(), body)
		if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", body, err)
		}

		f, err := os.OpenInRoot(filepath.Dir(name), body)
		if err != nil {
			t.Fatalf("open %s: %v", body, err)
		}

		files[fd] = f
	}

	return files
}

// filesInput returns a valid input for the checkout dir.
func filesInput(dir string) stepchild.FilesInput {
	return stepchild.FilesInput{
		Digest: "sha256:" + strings.Repeat("a", 64), TarSize: 3, Limits: stepchild.MaxFileSetLimits(), Millis: 60_000,
		Directory: dir, Outputs: nil,
	}
}

// newCheckout makes an empty checkout in a work directory of its own.
func newCheckout(t *testing.T) string {
	t.Helper()

	dir := filepath.Join(t.TempDir(), "checkout")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("make the checkout: %v", err)
	}

	return dir
}

// names returns the entries of dir.
func names(t *testing.T, dir string) string {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("list %s: %v", dir, err)
	}

	list := make([]string, 0, len(entries))
	for _, e := range entries {
		list = append(list, e.Name())
	}

	return strings.Join(list, " ")
}

// writeFiles calls WriteFiles with the parts of partFiles.
func writeFiles(ctx context.Context, t *testing.T, in *stepchild.FilesInput, w stepchild.FileSetUnpacker) error {
	t.Helper()

	files := partFiles(t)
	err := stepchild.WriteFiles(ctx, in, w, files[3], files[4])

	if closeErr := errors.Join(files[3].Close(), files[4].Close()); closeErr != nil {
		t.Errorf("close the files: %v", closeErr)
	}

	return err
}

// TestWriteFiles proves that the unpacker gets the file set, and that the checkout has the
// files and the mode of the launcher after the move.
func TestWriteFiles(t *testing.T) {
	t.Parallel()

	dir := newCheckout(t)
	in := filesInput(dir)
	in.Outputs = []string{"tfplan", "net/tfplan"}
	w := newTree(map[string]string{"main.tf": "code", "net/main.tf": "more"})

	// No file is in the checkout before the move.
	w.during = func() {
		if got := names(t, dir); got != "" {
			t.Errorf("the checkout has %q before the move", got)
		}
	}

	if err := writeFiles(t.Context(), t, &in, w); err != nil {
		t.Fatalf("WriteFiles = %v", err)
	}

	if got := names(t, dir); got != "main.tf net" {
		t.Errorf("the checkout has %q", got)
	}

	if got := names(t, filepath.Dir(dir)); got != "checkout" {
		t.Errorf("the work directory has %q, want the checkout only", got)
	}

	if info, err := os.Lstat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the checkout = %v, %v; want the mode 0700", info, err)
	}

	if string(w.got.Manifest) != "manifest" || w.tar != "tar" || w.got.Digest != in.Digest || w.got.TarSize != 3 ||
		w.got.Limits != in.Limits {
		t.Errorf("the unpacker got %+v and the tar file %q", w.got, w.tar)
	}
}

// TestWriteFilesRefuses proves that the checkout stays as it was after each failure, and
// that no staging directory stays.
func TestWriteFilesRefuses(t *testing.T) {
	t.Parallel()

	type run struct {
		in  *stepchild.FilesInput
		w   *treeWriter
		dir string
	}

	for _, tc := range []struct {
		name   string
		change func(t *testing.T, r *run)
		reason string
		left   string
	}{
		{"a tree that fails in the middle", func(_ *testing.T, r *run) { r.w.err = errUnpack }, "the disk is full", ""},
		{"no files", func(_ *testing.T, r *run) { r.w.files = nil }, "the directory has no files", ""},
		{
			"a file at an output", func(_ *testing.T, r *run) { r.in.Outputs = []string{"tfplan", "main.tf"} },
			`delete or rename "main.tf"`, "",
		},
		{"a link above an output", func(_ *testing.T, r *run) {
			r.w.links = map[string]string{"out": "missing"}
			r.in.Outputs = []string{"out/tfplan"}
		}, `delete or rename "out"`, ""},
		{"a manifest above the limit", func(_ *testing.T, r *run) { r.in.Limits.Manifest = 7 }, "the manifest is larger", ""},
		{"a checkout with a file", func(t *testing.T, r *run) {
			t.Helper()

			if err := os.WriteFile(filepath.Join(r.dir, "kept"), nil, 0o600); err != nil {
				t.Fatalf("write the file: %v", err)
			}
		}, "not empty", "kept"},
		{"a file that comes to the checkout during the unpack", func(t *testing.T, r *run) {
			t.Helper()

			r.w.during = func() {
				if err := os.WriteFile(filepath.Join(r.dir, "kept"), nil, 0o600); err != nil {
					t.Errorf("write the file: %v", err)
				}
			}
		}, "move the files to the checkout", "kept"},
		{"a link that comes in place of the checkout", func(t *testing.T, r *run) {
			t.Helper()

			other := t.TempDir()
			r.w.during = func() {
				if err := errors.Join(os.Remove(r.dir), os.Symlink(other, r.dir)); err != nil {
					t.Errorf("replace the checkout: %v", err)
				}
			}
		}, "move the files to the checkout", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := newCheckout(t)
			in := filesInput(dir)
			r := &run{in: &in, w: newTree(map[string]string{"main.tf": "code"}), dir: dir}
			tc.change(t, r)

			err := writeFiles(t.Context(), t, r.in, r.w)
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("WriteFiles = %v, want %q", err, tc.reason)
			}

			checkRefusedCheckout(t, dir, tc.left)
		})
	}
}

func checkRefusedCheckout(t *testing.T, dir, left string) {
	t.Helper()

	if got := names(t, dir); got != left {
		t.Errorf("the checkout has %q, want %q", got, left)
	}

	if got := names(t, filepath.Dir(dir)); got != "checkout" {
		t.Errorf("the work directory has %q, want the checkout only", got)
	}
}

// TestWriteFilesPlace proves that a link in place of the checkout, a staging directory that
// is there already and a program with no unpacker are refused before the unpack.
func TestWriteFilesPlace(t *testing.T) {
	t.Parallel()

	in := filesInput(newCheckout(t))
	if err := writeFiles(t.Context(), t, &in, nil); !errors.Is(err, stepchild.ErrNoUnpacker) {
		t.Errorf("WriteFiles with no unpacker = %v, want ErrNoUnpacker", err)
	}

	w := newTree(nil)
	w.during = func() { t.Error("the unpack started") }

	link := filepath.Join(t.TempDir(), "checkout")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatalf("make the link: %v", err)
	}

	in = filesInput(link)
	if err := writeFiles(t.Context(), t, &in, w); err == nil {
		t.Error("WriteFiles wrote to a link")
	}

	in = filesInput(newCheckout(t))

	staging := filepath.Join(filepath.Dir(in.Directory), stepchild.StagingName)
	if err := os.Mkdir(staging, 0o700); err != nil {
		t.Fatalf("make the staging directory: %v", err)
	}

	if err := writeFiles(t.Context(), t, &in, w); !errors.Is(err, os.ErrExist) {
		t.Errorf("WriteFiles with a staging directory = %v, want ErrExist", err)
	}

	if _, err := os.Lstat(staging); err != nil {
		t.Errorf("the staging directory of another program: %v", err)
	}
}

// TestWriteFilesStops proves that the end of the context ends the read of the tar file, and
// that a stop after the last read moves nothing.
func TestWriteFilesStops(t *testing.T) {
	t.Parallel()

	for _, late := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		in := filesInput(newCheckout(t))
		w := newTree(map[string]string{"main.tf": "code"})

		var u stepchild.FileSetUnpacker = w
		if late {
			u = &lateStop{treeWriter: w, stop: cancel}
		} else {
			w.during = cancel
		}

		if err := writeFiles(ctx, t, &in, u); !errors.Is(err, context.Canceled) {
			t.Errorf("late %t: WriteFiles = %v, want the end of the context", late, err)
		}

		if got := names(t, filepath.Dir(in.Directory)) + names(t, in.Directory); got != "checkout" {
			t.Errorf("late %t: the work directory has %q", late, got)
		}

		cancel()
	}
}

// lateStop stops the work after the last file.
type lateStop struct {
	*treeWriter

	stop func()
}

// Unpack implements stepchild.FileSetUnpacker.
func (l *lateStop) Unpack(set *stepchild.FileSet, tar io.ReadSeeker, root *os.Root) error {
	defer l.stop()

	return l.treeWriter.Unpack(set, tar, root)
}

// TestFilesInput proves that the child refuses an input that is not valid before it reads a
// descriptor, and that a valid one unpacks the file set.
func TestFilesInput(t *testing.T) {
	t.Parallel()

	encode := func(change func(in *stepchild.FilesInput)) func(in stepchild.FilesInput) string {
		return func(in stepchild.FilesInput) string {
			change(&in)

			raw, err := stepchild.EncodeFiles(&in)
			if err != nil {
				t.Errorf("encode: %v", err)
			}

			return string(raw)
		}
	}
	valid := encode(func(*stepchild.FilesInput) {})

	const badLimit = "a limit or the size of the tar file is not in its range"

	for _, tc := range []struct {
		name   string
		input  func(in stepchild.FilesInput) string
		reason string
	}{
		{"valid", valid, ""},
		{"empty", func(stepchild.FilesInput) string { return "" }, "decode the document"},
		{"two documents", func(in stepchild.FilesInput) string { return valid(in) + "{}" }, "text follows the document"},
		{"unknown field", func(in stepchild.FilesInput) string {
			return strings.Replace(valid(in), "{", `{"uid":0,`, 1)
		}, "unknown field"},
		{"too long", func(in stepchild.FilesInput) string {
			return valid(in) + strings.Repeat(" ", 16<<10)
		}, "more than 16384 bytes"},
		{"no time", encode(func(in *stepchild.FilesInput) { in.Millis = 0 }), "the time is not"},
		{"a relative directory", encode(func(in *stepchild.FilesInput) { in.Directory = "checkout" }), "clean absolute path"},
		{"an output outside", encode(func(in *stepchild.FilesInput) { in.Outputs = []string{"../x"} }), "clean local path"},
		{"no size", encode(func(in *stepchild.FilesInput) { in.TarSize = 0 }), badLimit},
		{"a size above the limit", encode(func(in *stepchild.FilesInput) { in.TarSize = in.Limits.Tar + 1 }), badLimit},
		{"no limit", encode(func(in *stepchild.FilesInput) { in.Limits.Entries = 0 }), badLimit},
		{"a manifest limit above the highest", encode(func(in *stepchild.FilesInput) { in.Limits.Manifest++ }), badLimit},
		{"a tar limit above the highest", encode(func(in *stepchild.FilesInput) { in.Limits.Tar++ }), badLimit},
		{"a content limit above the highest", encode(func(in *stepchild.FilesInput) { in.Limits.Content++ }), badLimit},
		{"a file limit above the highest", encode(func(in *stepchild.FilesInput) { in.Limits.File++ }), badLimit},
		{"an entry limit above the highest", encode(func(in *stepchild.FilesInput) { in.Limits.Entries++ }), badLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := newCheckout(t)
			w := newTree(map[string]string{"main.tf": "code"})
			f := &fake{unpacker: w, hardened: 0, umasks: nil, kills: nil, killErr: nil, files: partFiles(t)}
			got := call(f, nil, tc.input(filesInput(dir)), "files")

			checkFilesResult(t, got, f, w, dir, tc.reason)
		})
	}
}

func checkFilesResult(t *testing.T, got result, f *fake, w *treeWriter, dir, reason string) {
	t.Helper()

	if reason == "" {
		if got.code != 0 || got.out != `{"result":"ok"}` || names(t, dir) != "main.tf" ||
			len(f.umasks) != 1 || f.umasks[0] != 0o077 {
			t.Errorf("files = %+v with the umasks %v, want the files", got, f.umasks)
		}

		return
	}

	if got.code != 1 || !strings.Contains(got.stderr, reason) || got.out != "" || w.got != nil {
		t.Errorf("files = %+v, want the code 1 with %q and no unpack", got, reason)
	}
}

var errBadEntry = errors.New("entry 3 is bad")

// TestFilesAnswer proves what the child answers for a file set that it refuses.
func TestFilesAnswer(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, result string
		err          error
	}{
		{"content", stepchild.CheckoutCorrupt, &stepchild.FileSetError{TooLarge: false, Err: errBadEntry}},
		{"limit", stepchild.CheckoutTooLarge, &stepchild.FileSetError{TooLarge: true, Err: errBadEntry}},
		{"another error", stepchild.CheckoutFailed, errBadEntry},
	} {
		w := newTree(nil)
		w.err = tc.err
		f := &fake{unpacker: w, hardened: 0, umasks: nil, kills: nil, killErr: nil, files: partFiles(t)}

		in := filesInput(newCheckout(t))

		raw, err := stepchild.EncodeFiles(&in)
		if err != nil {
			t.Fatal(err)
		}

		var a stepchild.CheckoutAnswer

		got := call(f, nil, string(raw), "files")
		if err = json.Unmarshal([]byte(got.out), &a); err != nil || got.code != 1 || a.Result != tc.result ||
			a.Reason != "entry 3 is bad" {
			t.Errorf("%s: files = %+v, want the result %q", tc.name, got, tc.result)
		}
	}
}

// TestFilesArguments proves that the operation has no argument and that a missing
// descriptor is refused.
func TestFilesArguments(t *testing.T) {
	t.Parallel()

	f := &fake{unpacker: newTree(nil), hardened: 0, umasks: nil, kills: nil, killErr: nil, files: nil}

	if got := call(f, nil, "", "files", "/x"); got.code != 1 || f.hardened != 0 {
		t.Errorf("files with an argument = %+v, want a refusal of the arguments", got)
	}

	in := filesInput(newCheckout(t))

	raw, err := stepchild.EncodeFiles(&in)
	if err != nil {
		t.Fatal(err)
	}

	if got := call(f, nil, string(raw), "files"); got.code != 1 || !strings.Contains(got.stderr, "descriptor") {
		t.Errorf("files with no descriptor = %+v, want a refusal", got)
	}
}
