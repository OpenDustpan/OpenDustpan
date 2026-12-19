package gitwire

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

// Sizes of the pkt-line format.
const (
	// lengthSize is the length of the hex length that starts a pkt-line.
	lengthSize = 4
	// maxPayload is the largest data part of a pkt-line.
	maxPayload = 65516
	// bufferSize is the size of the read buffer. It holds two pkt-lines of
	// the largest size, so that the reader gives each data part from the
	// buffer, with no buffer of its own, and seldom moves a part of a
	// pkt-line to the start of the buffer.
	bufferSize = 2 * (lengthSize + maxPayload)
)

// The lengths that are not data: the special packets of protocol version 2.
const (
	lengthFlush       = 0
	lengthDelimiter   = 1
	lengthResponseEnd = 2
)

// pktKind is the kind of a pkt-line.
type pktKind uint8

// The kinds of a pkt-line.
const (
	pktData pktKind = iota + 1
	pktFlush
	pktDelimiter
	pktResponseEnd
)

// pktReader reads pkt-lines from a stream. It holds one buffer of
// bufferSize bytes and no other memory.
type pktReader struct {
	r *bufio.Reader
	// pending is the length of the data part that the last call of next
	// returned. The next call discards it.
	pending int
}

func newPktReader(r io.Reader) *pktReader {
	return &pktReader{r: bufio.NewReaderSize(r, bufferSize), pending: 0}
}

// next reads one pkt-line. For pktData it returns the data part, which is
// valid only until the next call. A stream that ends, also between two
// pkt-lines, is io.ErrUnexpectedEOF: the protocol ends each answer with a
// flush packet. It returns ErrProtocol for a length that is not four hex
// digits, that is 3, or that is above the largest pkt-line.
func (p *pktReader) next() (pktKind, []byte, error) {
	if err := p.discard(); err != nil {
		return 0, nil, err
	}

	head, err := p.r.Peek(lengthSize)
	if err != nil {
		return 0, nil, fmt.Errorf("read the length of a pkt-line: %w", unexpectedEOF(err))
	}

	var raw [lengthSize / 2]byte
	if _, err = hex.Decode(raw[:], head); err != nil {
		return 0, nil, fmt.Errorf("%w: the length of a pkt-line is not four hex digits", ErrProtocol)
	}

	p.pending = lengthSize

	switch n := int(binary.BigEndian.Uint16(raw[:])); {
	case n == lengthFlush:
		return pktFlush, nil, nil
	case n == lengthDelimiter:
		return pktDelimiter, nil, nil
	case n == lengthResponseEnd:
		return pktResponseEnd, nil, nil
	case n < lengthSize || n > lengthSize+maxPayload:
		return 0, nil, fmt.Errorf("%w: a pkt-line has the length %d", ErrProtocol, n)
	default:
		return p.data(n - lengthSize)
	}
}

// data returns the data part of n bytes of the pkt-line whose length next
// read.
func (p *pktReader) data(n int) (pktKind, []byte, error) {
	b, err := p.r.Peek(lengthSize + n)
	if err != nil {
		return 0, nil, fmt.Errorf("read a pkt-line of %d bytes: %w", n, unexpectedEOF(err))
	}

	p.pending = lengthSize + n
	b = b[lengthSize:]

	return pktData, b, nil
}

// discard moves the reader after the bytes that the last Peek gave.
func (p *pktReader) discard() error {
	if _, err := p.r.Discard(p.pending); err != nil {
		return fmt.Errorf("read a pkt-line: %w", unexpectedEOF(err))
	}

	p.pending = 0

	return nil
}

// end checks that the stream ends after the last pkt-line. It returns
// ErrProtocol for a byte after it.
func (p *pktReader) end() error {
	if err := p.discard(); err != nil {
		return err
	}

	switch _, err := p.r.Peek(1); {
	case errors.Is(err, io.EOF):
		return nil
	case err != nil:
		return fmt.Errorf("read the end of the answer: %w", err)
	default:
		return fmt.Errorf("%w: the answer has data after its last pkt-line", ErrProtocol)
	}
}

// unexpectedEOF returns io.ErrUnexpectedEOF for io.EOF, and err otherwise.
func unexpectedEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}

	return err
}

// appendPkt appends the pkt-line of the text line to dst. Each line of a
// request of this package is far below maxPayload.
func appendPkt(dst []byte, line string) []byte {
	return append(fmt.Appendf(dst, "%04x", lengthSize+len(line)), line...)
}

// The special packets of a request.
const (
	flushPkt     = "0000"
	delimiterPkt = "0001"
)
