//nolint:gosec // The object format SHA-1 of Git names its objects with this hash. Only this file can use it.
package gitpack

import (
	"crypto/sha1"
	"hash"
)

// newSHA1 returns the hash that names the objects of a repository with the object
// format SHA-1. It does not protect against a planned collision, so the launcher
// also checks the SHA-256 of the complete pack.
func newSHA1() hash.Hash {
	// nosemgrep: go.lang.security.audit.crypto.use_of_weak_crypto.use-of-sha1
	return sha1.New()
}
