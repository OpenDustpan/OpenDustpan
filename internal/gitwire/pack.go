package gitwire

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash"
	"io"

	"opendustpan.org/opendustpan/internal/logtext"
)

// The text of the answer to the command fetch.
const (
	errorPrefix       = "ERR "
	sectionShallow    = "shallow-info"
	sectionPackfile   = "packfile"
	shallowPrefix     = "shallow "
	maxShallowEntries = 1024
	// maxSideBytes is the largest number of bytes of the packfile section
	// that are not pack data: the progress text and the packets with no
	// pack data, with the length of each packet. The request asks for no
	// progress, so a Git host sends little or none. Without this limit,
	// such bytes would not count against the pack limit.
	maxSideBytes = 1 << 20
)

// The stream codes of the packfile section.
const (
	bandPack     = 1
	bandProgress = 2
	bandError    = 3
)

// The header of a pack: the signature, the version and the number of
// objects, each of four bytes.
const (
	packSignature  = "PACK"
	packHeaderSize = 12
	packVersion2   = 2
	packVersion3   = 3
)

// Result is the pack that a fetch wrote.
type Result struct {
	// Size is the number of bytes of the pack.
	Size int64
	// SHA256 is the hex SHA-256 of the bytes of the pack.
	SHA256 string
}

// readFetch reads the answer of the Git host to the command fetch, and
// writes the pack to w. The request ended the negotiation with "done" and
// asked for no other section, so the answer is an optional shallow-info
// section and the packfile section.
func readFetch(r io.Reader, w io.Writer, f ObjectFormat, limit int64) (Result, error) {
	p := newPktReader(r)

	section, err := sectionHeader(p)
	if err != nil {
		return Result{}, err
	}

	if section == sectionShallow {
		if skipErr := skipShallow(p, f); skipErr != nil {
			return Result{}, skipErr
		}

		if section, err = sectionHeader(p); err != nil {
			return Result{}, err
		}
	}

	if section != sectionPackfile {
		return Result{}, fmt.Errorf("%w: the answer has the section %q, not the pack", ErrProtocol,
			logtext.Clean(section))
	}

	sink := &packSink{w: w, sum: sha256.New(), size: 0, limit: limit, head: [packHeaderSize]byte{}}
	if bandErr := readBands(p, sink); bandErr != nil {
		return Result{}, bandErr
	}

	return sink.result(f)
}

// sectionHeader reads the pkt-line that starts a section, and returns its
// name. It returns ErrRemote for an error line of the Git host.
func sectionHeader(p *pktReader) (string, error) {
	kind, line, err := p.next()

	switch {
	case err != nil:
		return "", fmt.Errorf("read the answer to the fetch: %w", err)
	case kind != pktData:
		return "", fmt.Errorf("%w: the answer has no section where one must start", ErrProtocol)
	}

	if remoteErr := remoteError(line); remoteErr != nil {
		return "", remoteErr
	}

	return string(trimLF(line)), nil
}

// remoteError returns ErrRemote with the message of the Git host when line
// is an error line, and nil otherwise. A Git host can send an error line in
// place of each control line. The message is cleaned and cut, because the
// Git host controls it.
func remoteError(line []byte) error {
	message, found := bytes.CutPrefix(line, []byte(errorPrefix))
	if !found {
		return nil
	}

	return fmt.Errorf("%w: %s", ErrRemote, logtext.Clean(string(trimLF(message))))
}

// skipShallow reads the lines of the shallow-info section to its delimiter
// packet. The client keeps none: it asked for depth 1, and the launcher
// needs no history. Each line must name one object of the format f.
func skipShallow(p *pktReader, f ObjectFormat) error {
	for range maxShallowEntries + 1 {
		kind, line, err := p.next()

		switch {
		case err != nil:
			return fmt.Errorf("read the shallow commits of the answer: %w", err)
		case kind == pktDelimiter:
			return nil
		case kind != pktData:
			return fmt.Errorf("%w: the list of shallow commits has no delimiter packet", ErrProtocol)
		}

		text := string(trimLF(line))
		if len(text) < len(shallowPrefix) || text[:len(shallowPrefix)] != shallowPrefix ||
			!f.validObjectID(text[len(shallowPrefix):]) {
			return fmt.Errorf("%w: a line of the list of shallow commits is not valid", ErrProtocol)
		}
	}

	return fmt.Errorf("%w: the list of shallow commits has more than %d lines", ErrProtocol, maxShallowEntries)
}

// readBands reads the packfile section to its flush packet, and checks that
// the answer ends there. It writes the pack data to sink and reads over the
// progress text. It returns ErrRemote for the fatal error stream of the Git
// host.
func readBands(p *pktReader, sink *packSink) error {
	var side int

	for {
		kind, data, err := p.next()

		switch {
		case err != nil:
			return fmt.Errorf("read the pack: %w", err)
		case kind == pktFlush:
			return p.end()
		case kind != pktData || len(data) == 0:
			return fmt.Errorf("%w: the pack stream has a packet that is not data", ErrProtocol)
		}

		n, err := readBand(data, sink)
		if err != nil {
			return err
		}

		if side += n; side > maxSideBytes {
			return fmt.Errorf("%w: the pack stream has more than %d bytes that are not pack data", ErrProtocol,
				maxSideBytes)
		}
	}
}

// readBand reads one packet of the packfile section, which data holds after
// its length. It writes the pack data to sink, and returns the number of
// bytes of the packet that count against maxSideBytes: the bytes of a
// progress packet and of a pack packet with no pack data, with the length of
// the packet.
func readBand(data []byte, sink *packSink) (int, error) {
	switch data[0] {
	case bandPack:
		if _, err := sink.Write(data[1:]); err != nil {
			return 0, err
		}

		if len(data) == 1 {
			return lengthSize + len(data), nil
		}

		return 0, nil
	case bandProgress:
		return lengthSize + len(data), nil
	case bandError:
		return 0, fmt.Errorf("%w: %s", ErrRemote, logtext.Clean(string(data[1:])))
	default:
		return 0, fmt.Errorf("%w: the pack stream has the unknown stream code %d", ErrProtocol, data[0])
	}
}

// packSink writes the pack to w, counts its bytes against limit, computes
// its SHA-256 and keeps its header.
type packSink struct {
	w     io.Writer
	sum   hash.Hash
	size  int64
	limit int64
	head  [packHeaderSize]byte
}

// Write writes b. It returns ErrTooLarge, and writes no byte of b, when b
// takes the pack above the limit. It returns ErrProtocol as soon as the
// first bytes are not the header of a pack.
func (s *packSink) Write(b []byte) (int, error) {
	if int64(len(b)) > s.limit-s.size {
		return 0, fmt.Errorf("%w of %d bytes", ErrTooLarge, s.limit)
	}

	if s.size < packHeaderSize {
		copy(s.head[s.size:], b)

		if err := checkPackHeader(s.head[:min(packHeaderSize, s.size+int64(len(b)))]); err != nil {
			return 0, err
		}
	}

	s.sum.Write(b)
	s.size += int64(len(b))

	if _, err := s.w.Write(b); err != nil {
		return 0, &WriteError{Err: err}
	}

	return len(b), nil
}

// result returns the size and the hash of the pack. It returns ErrProtocol
// for a pack that is shorter than its header and its trailer, which is one
// hash of the object format f.
func (s *packSink) result(f ObjectFormat) (Result, error) {
	if s.size < int64(packHeaderSize+f.hashSize()) {
		return Result{}, fmt.Errorf("%w: the pack has %d bytes, less than its header and its trailer", ErrProtocol,
			s.size)
	}

	return Result{Size: s.size, SHA256: hex.EncodeToString(s.sum.Sum(nil))}, nil
}

// checkPackHeader checks the part of the header of a pack that head holds:
// the signature, and the version 2 or 3 when head holds it.
func checkPackHeader(head []byte) error {
	sig := head[:min(len(head), len(packSignature))]
	if string(sig) != packSignature[:len(sig)] {
		return fmt.Errorf("%w: the pack does not start with the pack signature", ErrProtocol)
	}

	const versionEnd = 8
	if len(head) < versionEnd {
		return nil
	}

	if v := binary.BigEndian.Uint32(head[len(packSignature):versionEnd]); v != packVersion2 && v != packVersion3 {
		return fmt.Errorf("%w: the pack has the version %d", ErrProtocol, v)
	}

	return nil
}
