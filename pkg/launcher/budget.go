package launcher

import (
	"fmt"

	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// The path budget of the helper socket. The longest socket path is
// "<volume>/steps-<26 characters>/s-<index>/helper.sock". The constants below
// are the one set that the check of --secrets-dir, the child, the path builder
// and the tests use.
const (
	// StepRootBytes is the length of the name of the step root: "steps-" and
	// 26 base32 characters.
	StepRootBytes = len("steps-") + 26
	// StepDirBytes is the longest name of the directory of a step: "s-" and
	// the digits of the largest index.
	StepDirBytes = len("s-") + len("9999")
	// SocketFixedBytes is the part of the longest socket path that the volume
	// directory does not own: three separators, the step root, the step
	// directory and the socket name.
	SocketFixedBytes = 1 + StepRootBytes + 1 + StepDirBytes + 1 + len(stepchild.HelperSocket)
	// MaxSecretsDirBytes is the longest memory volume directory: what is left
	// of the socket path limit after the fixed part.
	MaxSecretsDirBytes = stepchild.MaxSocketPath - SocketFixedBytes
	// MaxStepIndex is the largest index of the directory of a step.
	MaxStepIndex = stepchild.MaxStepIndex
)

// ErrSecretsDirLong reports a memory volume directory with more than
// MaxSecretsDirBytes bytes: the path of the helper socket would not fit
// sun_path. It wraps ErrUsage.
var ErrSecretsDirLong = fmt.Errorf("%w: the memory volume directory is too long", ErrUsage)

// checkSecretsDir refuses a memory volume directory that is too long.
//
// Defense in depth: the child and the kernel refuse a longer socket path too;
// this check stays so that the launcher refuses at its start, before any
// session exchange.
func checkSecretsDir(dir string) error {
	if len(dir) > MaxSecretsDirBytes {
		return fmt.Errorf("%w: %d bytes, at most %d", ErrSecretsDirLong, len(dir), MaxSecretsDirBytes)
	}

	return nil
}
