package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
)

// registryFileReader reads one registry file and checks it. The read that
// reaches the end returns io.EOF only when the bytes have the size and the
// SHA-256 of the entry, else an error that wraps ErrCorrupt. It asks the source
// for at most one byte more than the size, so an endless object ends the read.
type registryFileReader struct {
	source io.Reader
	digest hash.Hash
	entry  RegistryFileEntry
	read   int64
	// failed is the error that ended the read, and nil for io.EOF.
	failed error
	// complete reports that the read reached the end of the right bytes.
	complete bool
}

func newRegistryFileReader(source io.Reader, entry RegistryFileEntry) *registryFileReader {
	return &registryFileReader{
		source: io.LimitReader(source, entry.Size+1), digest: sha256.New(), entry: entry,
		read: 0, failed: nil, complete: false,
	}
}

// Read implements io.Reader.
func (r *registryFileReader) Read(p []byte) (int, error) {
	if r.failed != nil {
		return 0, r.failed
	}

	n, err := r.source.Read(p)
	r.read += int64(n)
	_, hashErr := r.digest.Write(p[:n])

	switch {
	case hashErr != nil:
		r.failed = fmt.Errorf("hash the file: %w", hashErr)
	case r.read > r.entry.Size:
		r.failed = fmt.Errorf("the file has more bytes than the %d of the manifest: %w", r.entry.Size, ErrCorrupt)
	case errors.Is(err, io.EOF):
		if r.failed = r.checkEnd(); r.failed == nil {
			r.complete = true

			return n, io.EOF
		}
	case err != nil:
		r.failed = fmt.Errorf("read the file: %w", err)
	default:
		return n, nil
	}

	return n, r.failed
}

// checkEnd compares the bytes of the whole file with the entry.
func (r *registryFileReader) checkEnd() error {
	if r.read != r.entry.Size {
		return fmt.Errorf("the file has %d bytes and the manifest says %d: %w", r.read, r.entry.Size, ErrCorrupt)
	}

	if hex.EncodeToString(r.digest.Sum(nil)) != r.entry.SHA256 {
		return fmt.Errorf("the file does not match its SHA-256 content key %q: %w", r.entry.SHA256, ErrCorrupt)
	}

	return nil
}
