//go:build linux

package run

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// sentMessage is one message of a step child: its data and its control message.
type sentMessage struct {
	data   string
	rights []byte
}

// receiveSent sends the messages as a step child does and returns the answer of
// receiveFile.
func receiveSent(t *testing.T, sends []sentMessage) (*os.File, error) {
	t.Helper()

	ends, err := newChannel()
	if err != nil {
		t.Fatalf("channel: %v", err)
	}

	defer closeQuietly(ends.own)

	for _, m := range sends {
		if err = syscall.Sendmsg(int(ends.child.Fd()), []byte(m.data), m.rights, nil, 0); err != nil {
			t.Fatalf("send: %v", err)
		}
	}

	closeQuietly(ends.child)

	return receiveFile(int(ends.own.Fd()))
}

// TestReceiveFileRefuses is the table of the hostile messages of a step child:
// the launcher takes no file from any of them.
func TestReceiveFileRefuses(t *testing.T) {
	t.Parallel()

	file, err := os.Create(filepath.Join(t.TempDir(), "f"))
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	t.Cleanup(func() { closeQuietly(file) })

	fd := int(file.Fd())
	one := syscall.UnixRights(fd)

	cases := []struct {
		name  string
		sends []sentMessage
		ok    bool
	}{
		{"one file", []sentMessage{{"F", one}}, true},
		{"no message", nil, false},
		{"another byte", []sentMessage{{"L", one}}, false},
		{"two bytes", []sentMessage{{"FF", one}}, false},
		{"a long message", []sentMessage{{"FFFFFFFF", one}}, false},
		{"no descriptor", []sentMessage{{"F", nil}}, false},
		{"two descriptors", []sentMessage{{"F", syscall.UnixRights(fd, fd)}}, false},
		{"many descriptors", []sentMessage{{"F", syscall.UnixRights(fd, fd, fd, fd, fd)}}, false},
		{"a second message", []sentMessage{{"F", one}, {"F", one}}, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := receiveSent(t, tc.sends)
			if got != nil {
				defer closeQuietly(got)
			}

			if tc.ok != (err == nil) || (err != nil && !errors.Is(err, ErrPlanFile)) {
				t.Fatalf("receiveFile = %v, %v, want ok %t", got, err, tc.ok)
			}
		})
	}
}

// TestCheckPlanFileRefuses checks the check of a received descriptor on its own,
// as if the step child had checked nothing.
func TestCheckPlanFileRefuses(t *testing.T) {
	t.Parallel()

	uid, err := effectiveUID()
	if err != nil {
		t.Fatalf("user: %v", err)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "f")

	if err = os.WriteFile(path, []byte("x"), ownerFileMode); err != nil {
		t.Fatalf("write: %v", err)
	}

	open := func(name string) *os.File {
		f, oerr := os.OpenInRoot("/", strings.TrimPrefix(name, "/"))
		if oerr != nil {
			t.Fatalf("open: %v", oerr)
		}

		t.Cleanup(func() { closeQuietly(f) })

		return f
	}

	if size, cerr := checkPlanFile(open(path), uid); cerr != nil || size != 1 {
		t.Fatalf("checkPlanFile = %d, %v, want 1", size, cerr)
	}

	if _, cerr := checkPlanFile(open(path), uid+1); !errors.Is(cerr, ErrPlanFile) {
		t.Fatalf("a file of another user = %v, want ErrPlanFile", cerr)
	}

	for _, name := range []string{dir, os.DevNull} {
		if _, cerr := checkPlanFile(open(name), uid); !errors.Is(cerr, ErrPlanFile) {
			t.Fatalf("%s = %v, want ErrPlanFile", name, cerr)
		}
	}
}

// TestPlanFileChecksThePath checks the path rule on its own: no path out of the
// checkout reaches the step child or the root.
func TestPlanFileChecksThePath(t *testing.T) {
	t.Parallel()

	var id stepIdentity

	for _, p := range []string{"", ".", "..", "../f", "/etc/passwd", "a/../../f", "a//b", "a\x00b", `a\b`} {
		if _, err := id.planFile(t.TempDir(), p, "create"); !errors.Is(err, ErrPlanFile) {
			t.Errorf("planFile(%q) = %v, want ErrPlanFile", p, err)
		}
	}
}

// TestPlanFileRefusesALinkedCheckout checks that the launcher with no step user
// opens and makes no plan file when a step left a link at the checkout.
//
// Removal test: open the checkout with os.OpenRoot in planFileInProcess.
func TestPlanFileRefusesALinkedCheckout(t *testing.T) {
	t.Parallel()

	target, link := t.TempDir(), filepath.Join(t.TempDir(), "checkout")
	if err := errors.Join(
		os.WriteFile(filepath.Join(target, "secret"), nil, 0o600), os.Symlink(target, link),
	); err != nil {
		t.Fatalf("make the entries: %v", err)
	}

	for operation, path := range map[string]string{"open": "secret", "create": "new"} {
		if _, err := planFileInProcess(link, path, operation); !errors.Is(err, ErrPlanFile) {
			t.Errorf("%s = %v, want ErrPlanFile", operation, err)
		}
	}

	if _, err := os.Lstat(filepath.Join(target, "new")); err == nil {
		t.Error("the launcher made a file through the link")
	}
}
