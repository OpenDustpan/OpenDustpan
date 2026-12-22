// Package gitwire is a client for one fetch over the smart HTTP transport of
// git, in protocol version 2. It asks a Git host for one commit with depth 1
// and streams the raw pack to a writer. It reads no object of the pack and
// writes no work tree.
//
// The client speaks protocol version 2 only. A Git host that answers in
// version 0 or 1, or with the "dumb" HTTP protocol, gets ErrUnsupported.
//
// Every byte from the Git host is untrusted. The client keeps one buffer of
// one pkt-line in memory, whatever the size of the pack, and it stops at the
// byte limit of the request. It sends a credential only over HTTPS to the
// host that the credential names. It follows no redirect: NewClient sets
// that rule on its own copy of the HTTP client, so no caller can turn it
// off.
package gitwire

import (
	"errors"
	"strconv"
)

var (
	// ErrInvalid reports a request that the client refuses before it sends
	// a byte: a repository address that is not a plain https URL, a commit
	// that is not an object ID of the format, a credential for another
	// host, or a byte limit that is not positive.
	ErrInvalid = errors.New("the fetch request is not valid")
	// ErrProtocol reports an answer of the Git host that breaks the git
	// protocol, for example a pkt-line with a length that is not valid.
	ErrProtocol = errors.New("the Git host broke the git protocol")
	// ErrUnsupported reports a Git host that cannot serve the fetch: it
	// does not speak protocol version 2 over smart HTTP, it has no shallow
	// fetch, or its repository has another object format.
	ErrUnsupported = errors.New("the Git host does not support this fetch")
	// ErrRemote reports a fetch that the Git host refused with a message
	// of its own, for example for a commit that it does not have.
	ErrRemote = errors.New("the Git host refused the fetch")
	// ErrTooLarge reports a pack above the byte limit of the request.
	ErrTooLarge = errors.New("the pack is larger than the limit")
	// ErrRedirect reports an answer that is a redirect, or that came from
	// another address than the address of the request.
	ErrRedirect = errors.New("the Git host answered with a redirect")
	// ErrStalled reports a Git host that sent no byte for the idle time of
	// the client.
	ErrStalled = errors.New("the Git host sent no data in the idle time")
)

// StatusError reports an HTTP status of the Git host that is not 200.
type StatusError struct {
	// Code is the HTTP status code.
	Code int
}

// Error returns the status code. It holds no part of the answer of the Git
// host.
func (e *StatusError) Error() string {
	return "the Git host answered with HTTP status " + strconv.Itoa(e.Code)
}

// WriteError reports an error of the writer of the pack. It is not an error
// of the Git host, so a caller can tell the two apart.
type WriteError struct {
	// Err is the error of the writer.
	Err error
}

// Error returns the error of the writer.
func (e *WriteError) Error() string {
	return "write the pack: " + e.Err.Error()
}

// Unwrap returns the error of the writer.
func (e *WriteError) Unwrap() error {
	return e.Err
}

// ObjectFormat is the hash of the objects of a repository.
type ObjectFormat string

// The object formats of git.
const (
	SHA1   ObjectFormat = "sha1"
	SHA256 ObjectFormat = "sha256"
)

// The lengths of an object ID in bytes.
const (
	sha1Size   = 20
	sha256Size = 32
)

// hashSize returns the length in bytes of an object ID of f, or 0 for a
// format that the client does not know.
func (f ObjectFormat) hashSize() int {
	switch f {
	case SHA1:
		return sha1Size
	case SHA256:
		return sha256Size
	default:
		return 0
	}
}

// validObjectID reports whether id is an object ID of f: lowercase hex
// digits of the length of the format.
func (f ObjectFormat) validObjectID(id string) bool {
	if size := f.hashSize(); size == 0 || len(id) != 2*size {
		return false
	}

	for i := range len(id) {
		if c := id[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}

	return true
}
