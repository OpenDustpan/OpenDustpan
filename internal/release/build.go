package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// ErrRecordCheck is returned when the release record check refuses the
// version.
var ErrRecordCheck = errors.New("the release record check refused the version")

// ErrMissingSource is returned when LICENSE or README.md is not a file at
// the root of the work tree.
var ErrMissingSource = errors.New("a source file of the archive is missing")

// ErrEmptyOutDir is returned when the output directory is empty.
var ErrEmptyOutDir = errors.New("the output directory is empty")

// Toolchain does the steps of a build that run other programs. ExecToolchain
// runs the real programs; a test gives stubs.
type Toolchain interface {
	// CheckRecord refuses a version that the release record does not list
	// with the migration files of the work tree.
	CheckRecord(ctx context.Context, version string) error
	// Compile writes the server binary for one platform, stamped with the
	// version, to out.
	Compile(ctx context.Context, p Platform, version, out string) error
	// Licenses writes the license files of the code linked into the binary
	// of one platform to the directory out.
	Licenses(ctx context.Context, p Platform, out string) error
}

// BuildOptions are the inputs of one build.
type BuildOptions struct {
	// Root is the root of the work tree: it holds LICENSE and README.md.
	Root string
	// Version is the release version, vMAJOR.MINOR.PATCH.
	Version string
	// OutDir is the directory of the archives and of SHA256SUMS.
	OutDir string
	// Tools runs the programs of the build.
	Tools Toolchain
}

// Build writes the four release archives and SHA256SUMS of one version to
// opts.OutDir.
//
// It checks the version, then runs the release record check, before it
// writes any file or builds anything. Two builds of one version from one
// work tree give byte equal files.
func Build(ctx context.Context, opts BuildOptions) error {
	// Allowlist of the version, before any file is written. Defense in depth:
	// the command line and the record check test the version too; this check
	// stays so that no file exists before the version is valid, and so that
	// the archive names, the stamp and the paths never hold an unchecked value.
	if err := CheckVersion(opts.Version); err != nil {
		return err
	}

	if opts.OutDir == "" {
		return ErrEmptyOutDir
	}

	// The release record must list the migrations of this version before
	// any build. Without its lines the checks of the shipped migrations
	// stay off.
	if err := opts.Tools.CheckRecord(ctx, opts.Version); err != nil {
		return fmt.Errorf("%w: %w", ErrRecordCheck, err)
	}

	for _, name := range []string{licenseName, readmeName} {
		info, err := os.Lstat(filepath.Join(opts.Root, name))
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("%w: %s", ErrMissingSource, filepath.Join(opts.Root, name))
		}
	}

	if err := os.MkdirAll(opts.OutDir, 0o755); err != nil { //nolint:gosec // The archives are public files.
		return fmt.Errorf("make the output directory: %w", err)
	}

	staging, err := os.MkdirTemp("", "release-build-")
	if err != nil {
		return fmt.Errorf("make the staging directory: %w", err)
	}
	defer os.RemoveAll(staging) //nolint:errcheck // A temporary directory: a failed removal loses no data.

	for _, p := range Platforms() {
		if err := buildOne(ctx, opts, staging, p); err != nil {
			return err
		}
	}

	return writeSums(opts.OutDir, ArchiveNames(opts.Version))
}

// buildOne stages and packs the archive of one platform.
func buildOne(ctx context.Context, opts BuildOptions, staging string, p Platform) error {
	dir := filepath.Join(staging, p.OS+"-"+p.Arch)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return fmt.Errorf("make the staging directory of %s/%s: %w", p.OS, p.Arch, err)
	}

	if err := opts.Tools.Compile(ctx, p, opts.Version, filepath.Join(dir, BinaryName)); err != nil {
		return fmt.Errorf("build %s/%s: %w", p.OS, p.Arch, err)
	}

	if err := opts.Tools.Licenses(ctx, p, filepath.Join(dir, thirdPartyName)); err != nil {
		return fmt.Errorf("license files of %s/%s: %w", p.OS, p.Arch, err)
	}

	for _, name := range []string{licenseName, readmeName} {
		if err := copyFile(filepath.Join(opts.Root, name), filepath.Join(dir, name)); err != nil {
			return err
		}
	}

	src, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open the staging directory of %s/%s: %w", p.OS, p.Arch, err)
	}
	defer src.Close() //nolint:errcheck // A directory opened for reading: a close error loses no data.

	return writeFile(opts.OutDir, ArchiveName(opts.Version, p), func(w io.Writer) error {
		return packArchive(w, src)
	})
}

// copyFile copies the file src to dst.
func copyFile(src, dst string) error {
	data, err := os.ReadFile(src) //nolint:gosec // src is LICENSE or README.md of the work tree.
	if err != nil {
		return fmt.Errorf("read %s: %w", src, err)
	}

	// dst is in the staging directory that this build made.
	if err := os.WriteFile(dst, data, 0o600); err != nil { //nolint:gosec // The path is not a caller value.
		return fmt.Errorf("write %s: %w", dst, err)
	}

	return nil
}

// writeFile writes the file name in dir with the bytes that fill writes. It
// writes a temporary file first and renames it, so that a failed build
// leaves no partial file under the final name.
func writeFile(dir, name string, fill func(w io.Writer) error) error {
	tmp, err := os.CreateTemp(dir, "."+name+".tmp-")
	if err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}

	tmpName := tmp.Name()
	defer os.Remove(tmpName) //nolint:errcheck // Gone after the rename; a failed removal loses no data.

	if err := fill(tmp); err != nil {
		return fmt.Errorf("write %s: %w", name, errors.Join(err, tmp.Close()))
	}

	if err := tmp.Chmod(fileMode); err != nil {
		return fmt.Errorf("write %s: %w", name, errors.Join(err, tmp.Close()))
	}

	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}

	if err := os.Rename(tmpName, filepath.Join(dir, name)); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}

	return nil
}

// writeSums writes SHA256SUMS in dir for the archives names: one line
// "<sha256>  <name>" for each archive, in name order, as sha256sum writes it.
func writeSums(dir string, names []string) error {
	sorted := slices.Clone(names)
	slices.Sort(sorted)

	var sums strings.Builder

	for _, name := range sorted {
		sum, err := fileSum(filepath.Join(dir, name))
		if err != nil {
			return err
		}

		sums.WriteString(sum + "  " + name + "\n")
	}

	return writeFile(dir, SumsName, func(w io.Writer) error {
		if _, err := io.WriteString(w, sums.String()); err != nil {
			return fmt.Errorf("write SHA256SUMS: %w", err)
		}

		return nil
	})
}

// fileSum returns the lowercase hex SHA-256 of the file at name.
func fileSum(name string) (string, error) {
	f, err := os.Open(name) //nolint:gosec // name is an archive that this build wrote.
	if err != nil {
		return "", fmt.Errorf("read %s: %w", filepath.Base(name), err)
	}
	defer f.Close() //nolint:errcheck // A file opened for reading: a close error loses no data.

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("read %s: %w", filepath.Base(name), err)
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

// ExecToolchain runs the real programs of a build in the work tree root. The
// output of each program goes to stdout and stderr.
type ExecToolchain struct {
	root   string
	stdout io.Writer
	stderr io.Writer
}

// NewExecToolchain returns the toolchain of the work tree root.
func NewExecToolchain(root string, stdout, stderr io.Writer) ExecToolchain {
	return ExecToolchain{root: root, stdout: stdout, stderr: stderr}
}

// CheckRecord runs scripts/check-release-record.sh with the version.
func (e ExecToolchain) CheckRecord(ctx context.Context, version string) error {
	// Defense in depth: Build checks the version first; this check stays so
	// that a new caller cannot pass an unchecked value to a program.
	if err := CheckVersion(version); err != nil {
		return err
	}

	return e.run(ctx, nil, filepath.Join(e.root, "scripts", "check-release-record.sh"), version)
}

// Compile runs go build for one platform, with the version as the stamp.
func (e ExecToolchain) Compile(ctx context.Context, p Platform, version, out string) error {
	// Defense in depth: Build checks the version first; this check stays so
	// that a new caller cannot pass an unchecked value to the linker flags.
	if err := CheckVersion(version); err != nil {
		return err
	}

	env := []string{"CGO_ENABLED=0", "GOOS=" + p.OS, "GOARCH=" + p.Arch}

	return e.run(ctx, env, "go", "build", "-trimpath", "-buildvcs=false",
		"-ldflags", "-X main.version="+version, "-o", out, "./cmd/opendustpan")
}

// Licenses runs scripts/third-party-licenses.sh for one platform.
func (e ExecToolchain) Licenses(ctx context.Context, p Platform, out string) error {
	return e.run(ctx, nil, filepath.Join(e.root, "scripts", "third-party-licenses.sh"), p.OS, p.Arch, out)
}

// run runs one program with an argument list, never through a shell. The
// child gets the environment of this process and the values of env.
func (e ExecToolchain) run(ctx context.Context, env []string, name string, args ...string) error {
	// An argument list, never a shell. name is go or a script of the work
	// tree; each argument is a checked version, a platform or a path.
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // See the comment above.
	cmd.Dir = e.root
	cmd.Stdout = e.stdout
	cmd.Stderr = e.stderr

	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(name), err)
	}

	return nil
}
