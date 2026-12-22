package forge

import "context"

// Prover seals and opens the proof of a commit that the adapter makes. The
// proof binds the trailer, the base commit, the branch, the digest of the
// changes and the repository to a key that
// only the server holds, so that a person with push access, who knows the job
// but not the key, cannot make a commit that FindCommit counts. The adapter
// holds no key: the Prover keeps it.
type Prover interface {
	// Ready reports whether the Prover has the key that it needs. It makes no
	// call, because Capabilities uses it. A Prover that is not ready fails each
	// Seal and Open with an error: it never says that a proof is bad because it
	// has no key.
	Ready() bool
	// Seal returns the proof for binding. Two calls with the same binding may
	// return different proofs; both open.
	Seal(ctx context.Context, binding []byte) ([]byte, error)
	// Open reports whether proof is a proof that Seal made for binding. A
	// proof that does not open, for any reason, is false and a nil error. An
	// error means that the Prover cannot decide, for example when it has no
	// key or when its key store does not answer.
	Open(ctx context.Context, binding, proof []byte) (bool, error)
}
