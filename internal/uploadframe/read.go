// Package uploadframe checks the lengths and plaintext hashes of a plan upload.
package uploadframe

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
)

const (
	headerSize = 80
	maxPart    = 256 << 20
	bufferSize = 32 << 10
)

var (
	// ErrInvalid reports a malformed or incomplete frame.
	ErrInvalid = errors.New("invalid plan upload")
	// ErrTooLarge reports a part or body over its limit.
	ErrTooLarge = errors.New("plan upload exceeds the size limit")
	// ErrDigest reports a plaintext hash mismatch.
	ErrDigest = errors.New("plan digest mismatch")
	// ErrIO reports a read or staging failure without dependency text.
	ErrIO = errors.New("cannot read or stage plan upload")
)

// Read copies the display and saved plan to private staging writers.
// Use -1 for an unknown content length. Discard both outputs on any error.
// Success does not establish that the plans are valid or correspond.
func Read(body io.Reader, contentLength int64, display, saved io.Writer) error {
	if contentLength > headerSize+2*maxPart {
		return ErrTooLarge
	}
	if contentLength < -1 {
		return ErrInvalid
	}

	var header [headerSize]byte
	if err := fill(body, header[:]); err != nil {
		return err
	}
	d := binary.BigEndian.Uint64(header[:8])
	a := binary.BigEndian.Uint64(header[8:16])
	if err := checkLengths(d, a, contentLength); err != nil {
		return err
	}

	buf := make([]byte, bufferSize)
	displayHash, err := copyPart(body, display, d, buf)
	if err != nil {
		return err
	}
	savedHash, err := copyPart(body, saved, a, buf)
	if err != nil {
		return err
	}
	if err := checkEnd(body, headerSize+d+a); err != nil {
		return err
	}
	if displayHash != [sha256.Size]byte(header[16:48]) || savedHash != [sha256.Size]byte(header[48:]) {
		return ErrDigest
	}
	return nil
}

func copyPart(body io.Reader, dst io.Writer, remaining uint64, buf []byte) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	h := sha256.New()
	out := io.MultiWriter(h, dst)
	for remaining > 0 {
		chunk := buf[:min(remaining, bufferSize)]
		if err := fill(body, chunk); err != nil {
			return sum, err
		}
		if _, err := out.Write(chunk); err != nil {
			return sum, ErrIO
		}
		remaining -= uint64(len(chunk))
	}
	h.Sum(sum[:0])
	return sum, nil
}

// Unlike io.ReadFull, keep a read failure that comes with the last byte.
func fill(body io.Reader, dst []byte) error {
	for len(dst) > 0 {
		n, err := readSome(body, dst)
		if err != nil && !errors.Is(err, io.EOF) {
			return ErrIO
		}
		dst = dst[n:]
		if errors.Is(err, io.EOF) && len(dst) > 0 {
			return ErrInvalid
		}
	}
	return nil
}

func checkEnd(body io.Reader, size uint64) error {
	var probe [1]byte
	n, err := readSome(body, probe[:])
	if n != 0 {
		if size == headerSize+2*maxPart {
			return ErrTooLarge
		}
		return ErrInvalid
	}
	if !errors.Is(err, io.EOF) {
		return ErrIO
	}
	return nil
}

func checkLengths(d, a uint64, contentLength int64) error {
	if d > maxPart || a > maxPart {
		return ErrTooLarge
	}
	if d == 0 || a == 0 {
		return ErrInvalid
	}
	if contentLength != -1 && contentLength != int64(headerSize+d+a) {
		return ErrInvalid
	}

	return nil
}

// Allow empty reads, but stop if the reader makes no progress.
func readSome(body io.Reader, dst []byte) (int, error) {
	const attempts = 100
	for range attempts {
		n, err := body.Read(dst)
		// The Reader contract requires exact EOF. A joined failure is not EOF.
		switch err {
		case io.EOF:
			return n, io.EOF
		case nil:
			if n != 0 {
				return n, nil
			}
		default:
			return 0, ErrIO
		}
	}
	return 0, ErrIO
}
