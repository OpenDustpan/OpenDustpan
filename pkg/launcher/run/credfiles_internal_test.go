package run

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// cfIdentity returns the identity of the launcher user, with no step user, so
// that a test writes the files in process.
func cfIdentity(t *testing.T) stepIdentity {
	t.Helper()

	return stepIdentity{user: nil, self: testOwner(t), exe: childExe}
}

// cfStepDir makes the directory of a step, s-0, in a new temporary directory,
// as the launcher user, and returns its path.
func cfStepDir(t *testing.T) string {
	t.Helper()

	sDir := filepath.Join(t.TempDir(), "s-0")
	if err := os.Mkdir(sDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	return sDir
}

// cfFile returns a credential file with the name, the variable and the content.
func cfFile(name, variable string, content []byte) protocol.CredentialFile {
	return protocol.CredentialFile{Name: name, Content: content, PathVariable: variable}
}

// cfFiles returns n credential files of size bytes each, with the names f000
// and up, all under KUBECONFIG.
func cfFiles(n, size int) []protocol.CredentialFile {
	files := make([]protocol.CredentialFile, 0, n)

	for i := range n {
		files = append(files, cfFile(fmt.Sprintf("f%03d.json", i), "KUBECONFIG", make([]byte, size)))
	}

	return files
}

// cfNoProfile checks that the profile directory of the step does not exist, so
// that a refused call wrote no file.
func cfNoProfile(t *testing.T, sDir string) {
	t.Helper()

	if _, err := os.Lstat(filepath.Join(sDir, profileDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("profile directory after the refusal: %v, want it absent", err)
	}
}

// cfTool returns the absolute path of a system tool, for the fake child.
func cfTool(t *testing.T, name string) string {
	t.Helper()

	path, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("the tool %s is missing: %v", name, err)
	}

	return path
}

// cfFakeChild writes a shell script that stands for the step child. It appends
// its user and group to rec, and it does the operations mkdir and write in the
// same way as the child. The script has no environment: it uses absolute paths.
func cfFakeChild(t *testing.T, dir, rec string) string {
	t.Helper()

	return cfFakeChildUmask(t, dir, rec, "077")
}

// cfFakeChildUmask is cfFakeChild with the umask of the child set to mask. A
// wide mask makes a child that leaves a file with a mode over 0600.
func cfFakeChildUmask(t *testing.T, dir, rec, mask string) string {
	t.Helper()

	script := fmt.Sprintf(`#!/bin/sh
umask %[5]s
{ %[1]s -u; %[1]s -g; } >> "%[2]s"
case "$1" in
mkdir) %[3]s -m 700 "$2/$3" ;;
write) %[4]s > "$2/$3/$4" ;;
*) exit 2 ;;
esac
`, cfTool(t, "id"), rec, cfTool(t, "mkdir"), cfTool(t, "cat"), mask)

	path := filepath.Join(dir, "fake-child")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatalf("write the fake child: %v", err)
	}

	// The step user runs the script, so it needs the execute bit for others.
	if err := syscall.Chmod(path, 0o755); err != nil {
		t.Fatalf("chmod the fake child: %v", err)
	}

	return path
}

// TestCredentialFilesRefuseHostileNames checks the name of each credential
// file at the boundary of writeProfileFiles. The refusal comes before any write.
func TestCredentialFilesRefuseHostileNames(t *testing.T) {
	t.Parallel()

	const variable = "KUBECONFIG"

	tests := []struct {
		name  string
		files []protocol.CredentialFile
	}{
		{"a parent path", []protocol.CredentialFile{cfFile("../x", variable, []byte("x"))}},
		{"an absolute path", []protocol.CredentialFile{cfFile("/etc/x", variable, []byte("x"))}},
		{"a separator", []protocol.CredentialFile{cfFile("a/b", variable, []byte("x"))}},
		{"two dots inside a name", []protocol.CredentialFile{cfFile("a..b", variable, []byte("x"))}},
		{"a dot", []protocol.CredentialFile{cfFile(".", variable, []byte("x"))}},
		{"an empty name", []protocol.CredentialFile{cfFile("", variable, []byte("x"))}},
		{"a name of 64 bytes", []protocol.CredentialFile{cfFile(strings.Repeat("a", 64), variable, []byte("x"))}},
		{"a NUL byte", []protocol.CredentialFile{cfFile("a\x00b", variable, []byte("x"))}},
		{"an upper-case name", []protocol.CredentialFile{cfFile("Key.json", variable, []byte("x"))}},
		{"a name twice", []protocol.CredentialFile{
			cfFile("key.json", variable, []byte("x")),
			cfFile("key.json", "AWS_SHARED_CREDENTIALS_FILE", []byte("y")),
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sDir := cfStepDir(t)

			got, err := writeProfileFiles(tc.files, cfIdentity(t), sDir)
			if !errors.Is(err, launcher.ErrCredentialFile) {
				t.Fatalf("writeProfileFiles = %v, %v, want ErrCredentialFile", got, err)
			}

			if got != nil {
				t.Fatalf("variable lines = %v, want none", got)
			}

			cfNoProfile(t, sDir)
		})
	}
}

// TestCredentialFilesRefuseHostileVariables checks the variable of each
// credential file. Each name of the allowlist is accepted, and each other name
// is refused with ErrCredentialVar before any write.
func TestCredentialFilesRefuseHostileVariables(t *testing.T) {
	t.Parallel()

	accepted := []string{
		"AWS_SHARED_CREDENTIALS_FILE",
		"AWS_WEB_IDENTITY_TOKEN_FILE",
		"GOOGLE_APPLICATION_CREDENTIALS",
		"KUBECONFIG",
		"ARM_CLIENT_CERTIFICATE_PATH",
		"ARM_CLIENT_ID_FILE_PATH",
		"ARM_CLIENT_SECRET_FILE_PATH",
		"ARM_OIDC_TOKEN_FILE_PATH",
	}

	refused := []string{
		"LD_PRELOAD",
		"LD_AUDIT",
		"PATH",
		"HOME",
		"LANG",
		"DUSTPAN_HELPER_SOCKET",
		"TF_CLI_CONFIG_FILE",
		"PULUMI_HOME",
		"GIT_CONFIG_GLOBAL",
		"HTTPS_PROXY",
		"https_proxy",
		"SSL_CERT_FILE",
		"AWS_CONFIG_FILE",
		"AWS_SECRET_ACCESS_KEY",
		"GOOGLE_EXTERNAL_ACCOUNT_ALLOW_EXECUTABLES",
		"kubeconfig",
		"KUBECONFIG_X",
		"X_KUBECONFIG",
		"KUBECONFIG=/tmp/x",
		"",
	}

	for _, name := range accepted {
		t.Run("accepts "+name, func(t *testing.T) {
			t.Parallel()

			sDir := cfStepDir(t)
			files := []protocol.CredentialFile{cfFile("key.json", name, []byte("x"))}

			got, err := writeProfileFiles(files, cfIdentity(t), sDir)
			if err != nil {
				t.Fatalf("writeProfileFiles: %v", err)
			}

			want := []string{name + "=" + filepath.Join(sDir, profileDir, "key.json")}
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Fatalf("variable lines = %q, want %q", got, want)
			}
		})
	}

	for _, name := range refused {
		t.Run("refuses "+name, func(t *testing.T) {
			t.Parallel()

			sDir := cfStepDir(t)
			files := []protocol.CredentialFile{cfFile("key.json", name, []byte("x"))}

			got, err := writeProfileFiles(files, cfIdentity(t), sDir)
			if !errors.Is(err, launcher.ErrCredentialVar) || !errors.Is(err, profile.ErrFileVariable) {
				t.Fatalf("writeProfileFiles = %v, %v, want ErrCredentialVar", got, err)
			}

			cfNoProfile(t, sDir)
		})
	}

	t.Run("refuses a variable twice", func(t *testing.T) {
		t.Parallel()

		sDir := cfStepDir(t)

		files := []protocol.CredentialFile{
			cfFile("a.json", "KUBECONFIG", []byte("x")),
			cfFile("b.json", "KUBECONFIG", []byte("y")),
		}

		if _, err := writeProfileFiles(files, cfIdentity(t), sDir); !errors.Is(err, launcher.ErrCredentialVar) {
			t.Fatalf("writeProfileFiles = %v, want ErrCredentialVar", err)
		}

		cfNoProfile(t, sDir)
	})
}

// TestCredentialFilesLimits checks the count and the size limits of the
// credential files. A count or a size one over the limit is refused before any
// write. The total limit is checked on the files alone, because the allowlist
// has eight names and so writeProfileFiles can hold at most eight files with
// one variable each.
func TestCredentialFilesLimits(t *testing.T) {
	t.Parallel()

	t.Run("64 files pass and 65 files are refused", cfCountLimit)
	t.Run("a file of 64 KiB is written and 64 KiB + 1 is refused", cfFileSizeLimit)
	t.Run("1 MiB in total passes and 1 MiB + 1 is refused", cfTotalSizeLimit)
}

// cfCountLimit checks the limit on the count of the credential files.
func cfCountLimit(t *testing.T) {
	t.Parallel()

	if err := checkCredentialLimits(cfFiles(launcher.MaxCredentialFiles, 1)); err != nil {
		t.Fatalf("checkCredentialLimits(64 files) = %v, want nil", err)
	}

	over := cfFiles(launcher.MaxCredentialFiles+1, 1)
	if err := checkCredentialLimits(over); !errors.Is(err, launcher.ErrCredentialFile) {
		t.Fatalf("checkCredentialLimits(65 files) = %v, want ErrCredentialFile", err)
	}

	sDir := cfStepDir(t)
	if _, err := writeProfileFiles(over, cfIdentity(t), sDir); !errors.Is(err, launcher.ErrCredentialFile) {
		t.Fatalf("writeProfileFiles(65 files) = %v, want ErrCredentialFile", err)
	}

	cfNoProfile(t, sDir)
}

// cfFileSizeLimit checks the limit on the size of one credential file.
func cfFileSizeLimit(t *testing.T) {
	t.Parallel()

	sDir := cfStepDir(t)

	atLimit := []protocol.CredentialFile{cfFile("big.bin", "KUBECONFIG", make([]byte, launcher.MaxCredentialFileBytes))}
	if _, err := writeProfileFiles(atLimit, cfIdentity(t), sDir); err != nil {
		t.Fatalf("writeProfileFiles(64 KiB) = %v, want nil", err)
	}

	info, err := os.Stat(filepath.Join(sDir, profileDir, "big.bin"))
	if err != nil || info.Size() != launcher.MaxCredentialFileBytes {
		t.Fatalf("big.bin = %v, %v, want 64 KiB", info, err)
	}

	other := cfStepDir(t)
	over := []protocol.CredentialFile{cfFile("big.bin", "KUBECONFIG", make([]byte, launcher.MaxCredentialFileBytes+1))}

	if _, err := writeProfileFiles(over, cfIdentity(t), other); !errors.Is(err, launcher.ErrCredentialFile) {
		t.Fatalf("writeProfileFiles(64 KiB + 1) = %v, want ErrCredentialFile", err)
	}

	cfNoProfile(t, other)
}

// cfTotalSizeLimit checks the limit on the total size of the credential files.
func cfTotalSizeLimit(t *testing.T) {
	t.Parallel()

	const size = 32 << 10 // Each file is under 64 KiB.

	atLimit := cfFiles(launcher.MaxCredentialBytes/size, size)
	if err := checkCredentialLimits(atLimit); err != nil {
		t.Fatalf("checkCredentialLimits(1 MiB) = %v, want nil", err)
	}

	last := cfFile("last.json", "AWS_WEB_IDENTITY_TOKEN_FILE", []byte("x"))
	if err := checkCredentialLimits(append(atLimit, last)); !errors.Is(err, launcher.ErrCredentialFile) {
		t.Fatalf("checkCredentialLimits(1 MiB + 1) = %v, want ErrCredentialFile", err)
	}
}

// TestCredentialFilesStayInRoot checks that no credential file is written
// outside the directory of the step. Each row puts a link, or a file, where the
// write would go.
func TestCredentialFilesStayInRoot(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		setup func(t *testing.T, sDir, outside string)
		// existing is the content that the file at the name must keep, or empty.
		existing string
	}{
		{"a link at profile", cfLinkAtProfile, ""},
		{"a link at a file name", cfLinkAtFile, ""},
		{"an existing file at a name", cfExistingFile, "old"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfCheckStayInRoot(t, tc.setup, tc.existing)
		})
	}

	t.Run("a parent path past the name check", cfParentPathStaysInRoot)
}

// cfParentPathStaysInRoot gives the write a name with a parent path, as if the
// name check failed. The root of the profile directory refuses it alone.
func cfParentPathStaysInRoot(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	sDir := filepath.Join(base, "s-0")
	outside := filepath.Join(base, "outside")

	for _, dir := range []string{sDir, filepath.Join(sDir, profileDir), outside} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}

	if err := cfIdentity(t).writeProfile(sDir, "../../outside/x", strings.NewReader("secret")); err == nil {
		t.Fatal("writeProfile = nil, want an error")
	}

	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatalf("the directory outside the step holds %v (%v), want nothing", entries, err)
	}
}

// cfLinkAtProfile puts a link to outside at the profile directory of sDir.
func cfLinkAtProfile(t *testing.T, sDir, outside string) {
	t.Helper()

	if err := os.Symlink(outside, filepath.Join(sDir, profileDir)); err != nil {
		t.Fatalf("symlink: %v", err)
	}
}

// cfLinkAtFile puts a link into outside at the file key.json of the profile
// directory of sDir.
func cfLinkAtFile(t *testing.T, sDir, outside string) {
	t.Helper()

	if err := os.Mkdir(filepath.Join(sDir, profileDir), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	link := filepath.Join(sDir, profileDir, "key.json")
	if err := os.Symlink(filepath.Join(outside, "target"), link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
}

// cfExistingFile puts a file with the content "old" at the file key.json of the
// profile directory of sDir.
func cfExistingFile(t *testing.T, sDir, _ string) {
	t.Helper()

	if err := os.Mkdir(filepath.Join(sDir, profileDir), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := os.WriteFile(filepath.Join(sDir, profileDir, "key.json"), []byte("old"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// cfCheckStayInRoot runs setup on a new step directory, then checks that
// writeProfileFiles fails, writes nothing outside the step, and keeps the
// content existing of key.json when existing is not empty.
func cfCheckStayInRoot(t *testing.T, setup func(t *testing.T, sDir, outside string), existing string) {
	t.Helper()

	base := t.TempDir()
	sDir := filepath.Join(base, "s-0")
	outside := filepath.Join(base, "outside")

	for _, dir := range []string{sDir, outside} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}

	setup(t, sDir, outside)

	files := []protocol.CredentialFile{cfFile("key.json", "KUBECONFIG", []byte("secret"))}
	if _, err := writeProfileFiles(files, cfIdentity(t), sDir); err == nil {
		t.Fatal("writeProfileFiles = nil, want an error")
	}

	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatalf("the directory outside the step holds %v (%v), want nothing", entries, err)
	}

	if existing == "" {
		return
	}

	data, err := os.ReadFile(filepath.Clean(filepath.Join(sDir, profileDir, "key.json")))
	if err != nil || string(data) != existing {
		t.Fatalf("the existing file = %q, %v, want %q unchanged", data, err, existing)
	}
}

// TestCredentialFilesModeAndOwner checks the mode and the owner of each
// credential file. The first row runs a fake child with the credential of the
// step user, and the child records that credential. The other rows give
// checkProfileFile a file that the launcher user made.
func TestCredentialFilesModeAndOwner(t *testing.T) {
	t.Parallel()

	t.Run("the child writes 0600 as the step user", cfChildWritesAsStepUser)
	t.Run("a file that the launcher user made is refused", cfLauncherFileRefused)
	t.Run("a file with the wrong mode is refused", cfWideFileRefused)
	t.Run("a file with the wrong user only is refused", cfWrongUserRefused)
	t.Run("a file with the wrong group only is refused", cfWrongGroupRefused)
	t.Run("a link to a valid file is refused", cfLinkRefused)
	t.Run("a directory is refused", cfDirectoryRefused)
	t.Run("a FIFO is refused", cfFIFORefused)
	t.Run("a missing file is refused", cfMissingRefused)
	t.Run("the open file checks refuse a FIFO", cfOpenFIFORefused)
	t.Run("the open file checks refuse a directory", cfOpenDirRefused)
	t.Run("the open of a FIFO does not block", cfOpenNonBlocking)
	t.Run("a child that leaves a wide mode is refused", cfWideChildRefused)
}

// cfProfileWith makes the profile directory of a new step directory and
// returns the step directory.
func cfProfileWith(t *testing.T) string {
	t.Helper()

	sDir := cfStepDir(t)

	if err := os.Mkdir(filepath.Join(sDir, profileDir), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	return sDir
}

// cfWrongUserRefused checks that a file with the right group and mode, and
// another user, is refused. The user is the only field that is wrong.
func cfWrongUserRefused(t *testing.T) {
	t.Parallel()

	sDir := cfProfileWith(t)
	profDir := filepath.Join(sDir, profileDir)
	if err := os.WriteFile(filepath.Join(profDir, "key.json"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	want := cfIdentity(t).owner()
	want.UID++

	if err := checkProfileFile(sDir, "key.json", want); !errors.Is(err, ErrStepOwner) {
		t.Fatalf("checkProfileFile = %v, want ErrStepOwner", err)
	}
}

// cfWrongGroupRefused checks that a file with the right user and mode, and
// another group, is refused. The group is the only field that is wrong.
func cfWrongGroupRefused(t *testing.T) {
	t.Parallel()

	sDir := cfProfileWith(t)
	profDir := filepath.Join(sDir, profileDir)
	if err := os.WriteFile(filepath.Join(profDir, "key.json"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	want := cfIdentity(t).owner()
	want.GID++

	if err := checkProfileFile(sDir, "key.json", want); !errors.Is(err, ErrStepOwner) {
		t.Fatalf("checkProfileFile = %v, want ErrStepOwner", err)
	}
}

// cfLinkRefused checks that a link in the profile directory is refused, also
// when it points to a valid file of the right owner and mode inside the same
// directory. Only the no-follow open refuses it.
func cfLinkRefused(t *testing.T) {
	t.Parallel()

	sDir := cfProfileWith(t)
	profDir := filepath.Join(sDir, profileDir)
	if err := os.WriteFile(filepath.Join(profDir, "real.json"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	if err := os.Symlink("real.json", filepath.Join(profDir, "link.json")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	own := cfIdentity(t).owner()

	if err := checkProfileFile(sDir, "real.json", own); err != nil {
		t.Fatalf("checkProfileFile of the real file = %v, want nil", err)
	}

	if err := checkProfileFile(sDir, "link.json", own); !errors.Is(err, ErrStepOwner) {
		t.Fatalf("checkProfileFile of the link = %v, want ErrStepOwner", err)
	}
}

// cfDirectoryRefused checks that a directory with the right owner and a mode
// of 0600 is refused. Only the type check refuses it.
func cfDirectoryRefused(t *testing.T) {
	t.Parallel()

	sDir := cfProfileWith(t)
	profDir := filepath.Join(sDir, profileDir)
	dir := filepath.Join(profDir, "dir.json")

	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := syscall.Chmod(dir, 0o600); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	if err := checkProfileFile(sDir, "dir.json", cfIdentity(t).owner()); !errors.Is(err, ErrStepOwner) {
		t.Fatalf("checkProfileFile = %v, want ErrStepOwner", err)
	}
}

// cfFIFORefused checks that a FIFO with the right owner and a mode of 0600 is
// refused, and that the check does not block on it.
func cfFIFORefused(t *testing.T) {
	t.Parallel()

	sDir := cfProfileWith(t)
	profDir := filepath.Join(sDir, profileDir)

	if err := syscall.Mkfifo(filepath.Join(profDir, "fifo.json"), 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	// A check that blocks on the FIFO ends with the test binary timeout.
	if err := checkProfileFile(sDir, "fifo.json", cfIdentity(t).owner()); !errors.Is(err, ErrStepOwner) {
		t.Fatalf("checkProfileFile = %v, want ErrStepOwner", err)
	}
}

// cfWideChildRefused runs a fake child with a wide umask, so that its file has
// a mode over 0600, and checks that writeProfileFiles refuses the result after
// the write.
func cfWideChildRefused(t *testing.T) {
	t.Parallel()

	e := newChildEnv(t)

	id := e.id
	id.exe = cfFakeChildUmask(t, e.base, filepath.Join(e.stepRoot, "creds"), "000")

	root, err := os.OpenRoot(e.stepRoot)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}

	t.Cleanup(func() { closeRoot(root) })

	if err = id.mkdir(root, "s-0"); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	files := []protocol.CredentialFile{cfFile("key.json", "KUBECONFIG", []byte("secret"))}

	got, err := writeProfileFiles(files, id, filepath.Join(e.stepRoot, "s-0"))
	if !errors.Is(err, ErrStepOwner) || got != nil {
		t.Fatalf("writeProfileFiles = %v, %v, want no lines and ErrStepOwner", got, err)
	}
}

// cfChildWritesAsStepUser runs a fake child that records its credential, and
// checks that each write ran as the step user and made a file of mode 0600.
func cfChildWritesAsStepUser(t *testing.T) {
	t.Parallel()

	e := newChildEnv(t)
	rec := filepath.Join(e.stepRoot, "creds")

	id := e.id
	id.exe = cfFakeChild(t, e.base, rec)

	root, err := os.OpenRoot(e.stepRoot)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}

	t.Cleanup(func() { closeRoot(root) })

	if err = id.mkdir(root, "s-0"); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	sDir := filepath.Join(e.stepRoot, "s-0")

	files := []protocol.CredentialFile{cfFile("key.json", "KUBECONFIG", []byte("secret"))}

	got, err := writeProfileFiles(files, id, sDir)
	if err != nil {
		t.Fatalf("writeProfileFiles: %v", err)
	}

	want := "KUBECONFIG=" + filepath.Join(sDir, profileDir, "key.json")
	if len(got) != 1 || got[0] != want {
		t.Fatalf("variable lines = %q, want %q", got, want)
	}

	cfCheckRecord(t, rec)

	uid, mode := owner(t, filepath.Join(sDir, profileDir, "key.json"))
	if uid != stepUID || mode.Perm() != 0o600 {
		t.Fatalf("key.json = owner %d, mode %v, want the step user and 0600", uid, mode)
	}
}

// cfCheckRecord checks that each user and group in the record rec of the fake
// child is the step user and the step group.
func cfCheckRecord(t *testing.T, rec string) {
	t.Helper()

	raw, err := os.ReadFile(filepath.Clean(rec))
	if err != nil {
		t.Fatalf("read the record of the fake child: %v", err)
	}

	ids := strings.Fields(string(raw))
	if len(ids) == 0 || len(ids)%2 != 0 {
		t.Fatalf("record = %q, want pairs of user and group", raw)
	}

	for i := 0; i < len(ids); i += 2 {
		if ids[i] != strconv.Itoa(stepUID) || ids[i+1] != strconv.Itoa(stepGID) {
			t.Fatalf("the child ran as %s:%s, want %d:%d", ids[i], ids[i+1], stepUID, stepGID)
		}
	}
}

// cfLauncherFileRefused checks that checkProfileFile refuses a file that the
// launcher user owns when it wants the step user.
func cfLauncherFileRefused(t *testing.T) {
	t.Parallel()

	sDir := cfStepDir(t)
	profDir := filepath.Join(sDir, profileDir)

	if err := os.Mkdir(profDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := os.WriteFile(filepath.Join(profDir, "key.json"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	// The file has the launcher user as owner, not the step user.
	stepOwner := launcher.Owner{UID: stepUID, GID: stepGID}
	if err := checkProfileFile(sDir, "key.json", stepOwner); !errors.Is(err, ErrStepOwner) {
		t.Fatalf("checkProfileFile = %v, want ErrStepOwner", err)
	}
}

// cfWideFileRefused checks that checkProfileFile refuses a file of mode 0644.
func cfWideFileRefused(t *testing.T) {
	t.Parallel()

	sDir := cfStepDir(t)
	profDir := filepath.Join(sDir, profileDir)

	if err := os.Mkdir(profDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	path := filepath.Join(profDir, "wide.json")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	if err := syscall.Chmod(path, 0o644); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	if err := checkProfileFile(sDir, "wide.json", cfIdentity(t).owner()); !errors.Is(err, ErrStepOwner) {
		t.Fatalf("checkProfileFile = %v, want ErrStepOwner", err)
	}
}

// cfMissingRefused checks that a name with no entry in the profile directory is
// refused: the lstat of the entry fails.
func cfMissingRefused(t *testing.T) {
	t.Parallel()

	sDir := cfProfileWith(t)

	err := checkProfileFile(sDir, "missing.json", cfIdentity(t).owner())
	if !errors.Is(err, ErrStepOwner) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("checkProfileFile = %v, want ErrStepOwner that wraps a missing file", err)
	}
}

// cfOpenProfile opens name in the profile directory of sDir with
// openProfileFile, as the check does after its lstat.
func cfOpenProfile(t *testing.T, sDir, name string) *os.File {
	t.Helper()

	root, err := os.OpenRoot(filepath.Join(sDir, profileDir))
	if err != nil {
		t.Fatalf("open root: %v", err)
	}

	t.Cleanup(func() { closeRoot(root) })

	f, err := openProfileFile(root, name)
	if err != nil {
		t.Fatalf("openProfileFile: %v", err)
	}

	t.Cleanup(func() { closeQuietly(f) })

	return f
}

// cfOpenFIFORefused sends a FIFO with the right owner and a mode of 0600
// straight to the checks of the open file, as if the lstat check were absent.
func cfOpenFIFORefused(t *testing.T) {
	t.Parallel()

	sDir := cfProfileWith(t)

	if err := syscall.Mkfifo(filepath.Join(sDir, profileDir, "fifo.json"), 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	f := cfOpenProfile(t, sDir, "fifo.json")

	if err := checkOpenProfileFile(f, cfIdentity(t).owner()); !errors.Is(err, ErrStepOwner) {
		t.Fatalf("checkOpenProfileFile = %v, want ErrStepOwner", err)
	}
}

// cfOpenDirRefused sends a directory with the right owner and a mode of 0600
// straight to the checks of the open file. Only the type check refuses it.
func cfOpenDirRefused(t *testing.T) {
	t.Parallel()

	sDir := cfProfileWith(t)
	dir := filepath.Join(sDir, profileDir, "dir.json")

	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := syscall.Chmod(dir, 0o600); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	f := cfOpenProfile(t, sDir, "dir.json")

	if err := checkOpenProfileFile(f, cfIdentity(t).owner()); !errors.Is(err, ErrStepOwner) {
		t.Fatalf("checkOpenProfileFile = %v, want ErrStepOwner", err)
	}
}

// cfOpenNonBlocking checks that openProfileFile opens a FIFO in the mode that
// does not block. A FIFO with no writer would block an open without that mode.
// The open runs in a goroutine, so a missing mode fails the test after a short
// wait and does not hang it. The cleanup opens the write end of the FIFO, which
// lets a blocked open return and the goroutine end.
func cfOpenNonBlocking(t *testing.T) {
	t.Parallel()

	sDir := cfProfileWith(t)
	fifo := filepath.Join(sDir, profileDir, "fifo.json")

	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	root, err := os.OpenRoot(filepath.Join(sDir, profileDir))
	if err != nil {
		t.Fatalf("open root: %v", err)
	}

	t.Cleanup(func() { closeRoot(root) })

	type opened struct {
		f   *os.File
		err error
	}

	done := make(chan opened, 1)
	received := false

	go func() {
		f, openErr := openProfileFile(root, "fifo.json")
		done <- opened{f: f, err: openErr}
	}()

	// Unblock a blocked open on every path, then close the file that it gave.
	t.Cleanup(func() {
		w, wErr := root.OpenFile("fifo.json", os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if wErr == nil {
			closeQuietly(w)
		}

		if received {
			return
		}

		if got := <-done; got.f != nil {
			closeQuietly(got.f)
		}
	})

	wait := time.NewTimer(5 * time.Second)
	defer wait.Stop()

	var got opened

	select {
	case got = <-done:
		received = true
	case <-wait.C:
		t.Fatal("openProfileFile did not return for a FIFO with no writer, want a non-blocking open")
	}

	if got.err != nil {
		t.Fatalf("openProfileFile: %v", got.err)
	}

	t.Cleanup(func() { closeQuietly(got.f) })

	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, got.f.Fd(), syscall.F_GETFL, 0)
	if errno != 0 {
		t.Fatalf("fcntl: %v", errno)
	}

	if flags&syscall.O_NONBLOCK == 0 {
		t.Fatalf("the file status flags = %#x, want O_NONBLOCK set", flags)
	}
}

// TestToolCredentialMasks passes the output of cat through the step log pump.
func TestToolCredentialMasks(t *testing.T) {
	t.Parallel()

	var out strings.Builder

	log := launcher.NewMasker(func(p []byte) error {
		_, err := out.Write(p)

		return err
	})
	creds := protocol.CredentialsResponse{
		Token: "sample-job-value", ExpiresAt: time.Time{},
		Files: []protocol.CredentialFile{
			cfFile("key.json", "GOOGLE_APPLICATION_CREDENTIALS", []byte("first\nsecond\n")),
			cfFile("config", "KUBECONFIG", []byte("another file")),
		},
	}

	lines, err := prepareToolFiles(&creds, cfIdentity(t), cfStepDir(t), log)
	if err != nil {
		t.Fatal(err)
	}

	if len(lines) != len(creds.Files) {
		t.Fatalf("got %d variables for %d files", len(lines), len(creds.Files))
	}

	for i, line := range lines {
		path, ok := strings.CutPrefix(line, creds.Files[i].PathVariable+"=")
		if !ok {
			t.Fatalf("missing variable for file %d", i)
		}

		// #nosec G204 -- cat reads a file in the test's own temporary directory.
		data, err := exec.CommandContext(t.Context(), cfTool(t, "cat"), path).Output()
		if err != nil {
			t.Fatal(err)
		}

		if err := pump(bytes.NewReader(data), log); err != nil {
			t.Fatal(err)
		}
	}

	if err := log.Mask([]byte(creds.Token)); err != nil {
		t.Fatal(err)
	}

	if err := log.Close(); err != nil {
		t.Fatal(err)
	}

	if out.String() != strings.Repeat(launcher.MaskText, len(lines)+1) {
		t.Fatal("the step log did not mask each whole file and the job token")
	}
}

// A full masker must stop preparation even when the file write succeeded.
func TestToolCredentialMasksFull(t *testing.T) {
	t.Parallel()

	log := launcher.NewMasker(func([]byte) error { return nil })
	for i := range launcher.MaxMaskValues - 1 {
		if err := log.Add([]byte(fmt.Sprintf("value-%d", i))); err != nil {
			t.Fatal(err)
		}
	}

	creds := protocol.CredentialsResponse{
		Token: "last-slot", ExpiresAt: time.Time{},
		Files: []protocol.CredentialFile{cfFile("config", "KUBECONFIG", []byte("one too many"))},
	}

	lines, err := prepareToolFiles(&creds, cfIdentity(t), cfStepDir(t), log)
	if !errors.Is(err, launcher.ErrMaskerFull) || lines != nil {
		t.Fatalf("got %d variables and error %v, want no variables and ErrMaskerFull", len(lines), err)
	}
}
