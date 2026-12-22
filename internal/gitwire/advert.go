package gitwire

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/internal/logtext"
)

// Limits of a capability advertisement.
const (
	// maxAdvertisement is the largest advertisement in bytes. An
	// advertisement of protocol version 2 lists no ref, so it is small.
	maxAdvertisement = 64 << 10
	// maxCapabilities is the largest number of capability lines.
	maxCapabilities = 256
)

// The text of the advertisement of protocol version 2.
const (
	serviceLine   = "# service=git-upload-pack"
	servicePrefix = "# service="
	versionLine   = "version 2"
)

// The capabilities that the client reads. It ignores every other key, as
// the protocol asks.
const (
	capAgent        = "agent"
	capFetch        = "fetch"
	capObjectFormat = "object-format"
	featureShallow  = "shallow"
)

// advertisement holds what the client needs from the capability
// advertisement of a Git host.
type advertisement struct {
	// fetch is true when the host has the command fetch, and shallow when
	// that command takes a depth.
	fetch   bool
	shallow bool
	// agent is true when the host takes the capability agent.
	agent bool
	// objectFormat is the object format of the repository, and
	// hasObjectFormat is true when the host named it. A host that does not
	// name it has SHA-1 objects.
	objectFormat    ObjectFormat
	hasObjectFormat bool
}

// readAdvertisement reads the answer of the Git host to the first request.
// It returns ErrUnsupported for an answer that is not protocol version 2,
// and ErrProtocol for an advertisement that is not valid or is above
// maxAdvertisement.
func readAdvertisement(r io.Reader) (advertisement, error) {
	p := newPktReader(&capReader{r: r, left: maxAdvertisement})

	ad := advertisement{fetch: false, shallow: false, agent: false, objectFormat: SHA1, hasObjectFormat: false}

	if err := readVersion(p); err != nil {
		return ad, err
	}

	seen := make([]string, 0, maxCapabilities)

	for {
		kind, line, err := p.next()

		switch {
		case err != nil:
			return ad, fmt.Errorf("read the capability advertisement: %w", err)
		case kind == pktFlush:
			return ad, p.end()
		case kind != pktData || len(seen) == maxCapabilities:
			return ad, fmt.Errorf("%w: the capability advertisement is not a list of at most %d lines", ErrProtocol,
				maxCapabilities)
		}

		if remoteErr := remoteError(line); remoteErr != nil {
			return ad, remoteErr
		}

		key, value, _ := strings.Cut(string(trimLF(line)), "=")
		if !validKey(key) || slices.Contains(seen, key) {
			return ad, fmt.Errorf("%w: the capability %q is not valid or is there twice", ErrProtocol,
				logtext.Clean(key))
		}

		seen = append(seen, key)
		ad.set(key, value)
	}
}

// readVersion reads the start of the advertisement: the line "version 2",
// after the service announcement of the smart HTTP transport when the host
// sends one.
func readVersion(p *pktReader) error {
	kind, line, err := p.next()
	if err != nil {
		return fmt.Errorf("read the capability advertisement: %w", err)
	}

	if kind == pktData && bytes.HasPrefix(line, []byte(servicePrefix)) {
		if kind, line, err = afterService(p, line); err != nil {
			return err
		}
	}

	if kind != pktData {
		return fmt.Errorf("%w: it did not answer in protocol version 2", ErrUnsupported)
	}

	if remoteErr := remoteError(line); remoteErr != nil {
		return remoteErr
	}

	if string(trimLF(line)) != versionLine {
		return fmt.Errorf("%w: it did not answer in protocol version 2", ErrUnsupported)
	}

	return nil
}

// afterService checks the service announcement in line and the flush packet
// after it, and returns the pkt-line that follows them.
func afterService(p *pktReader, line []byte) (pktKind, []byte, error) {
	if string(trimLF(line)) != serviceLine {
		return 0, nil, fmt.Errorf("%w: the Git host announced another service", ErrProtocol)
	}

	kind, _, err := p.next()
	if err != nil {
		return 0, nil, fmt.Errorf("read the capability advertisement: %w", err)
	}

	if kind != pktFlush {
		return 0, nil, fmt.Errorf("%w: no flush packet after the service announcement", ErrProtocol)
	}

	if kind, line, err = p.next(); err != nil {
		return 0, nil, fmt.Errorf("read the capability advertisement: %w", err)
	}

	return kind, line, nil
}

// set records the capability key with its value.
func (a *advertisement) set(key, value string) {
	switch key {
	case capAgent:
		a.agent = true
	case capFetch:
		a.fetch = true
		a.shallow = slices.Contains(strings.Split(value, " "), featureShallow)
	case capObjectFormat:
		a.objectFormat, a.hasObjectFormat = ObjectFormat(value), true
	default:
	}
}

// check returns ErrUnsupported when the host cannot serve a fetch of one
// commit with depth 1 in the object format f.
func (a *advertisement) check(f ObjectFormat) error {
	switch {
	case !a.fetch || !a.shallow:
		return fmt.Errorf("%w: it has no fetch command with a depth", ErrUnsupported)
	case a.objectFormat != f:
		return fmt.Errorf("%w: its repository has the object format %q, the request has %q", ErrUnsupported,
			logtext.Clean(string(a.objectFormat)), f)
	default:
		return nil
	}
}

// validKey reports whether key is a capability key: letters, digits, "-"
// and "_".
func validKey(key string) bool {
	if key == "" {
		return false
	}

	for i := range len(key) {
		c := key[i]

		letter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if !letter && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}

	return true
}

// trimLF takes one line feed off the end of line. A sender may end a text
// pkt-line with one, and a receiver must not require it.
func trimLF(line []byte) []byte {
	return bytes.TrimSuffix(line, []byte{'\n'})
}

// capReader reads at most left bytes of r, and then returns ErrProtocol, so
// that an advertisement with no end cannot hold the client.
type capReader struct {
	r    io.Reader
	left int
}

func (c *capReader) Read(p []byte) (int, error) {
	// At the limit, one more byte tells an advertisement of exactly the
	// limit, which ends here, from a larger one.
	if c.left <= 0 {
		var one [1]byte
		if n, err := c.r.Read(one[:]); n == 0 && errors.Is(err, io.EOF) {
			return 0, io.EOF
		}

		return 0, fmt.Errorf("%w: the capability advertisement is larger than %d bytes", ErrProtocol,
			maxAdvertisement)
	}

	n, err := c.r.Read(p[:min(len(p), c.left)])
	c.left -= n

	switch {
	case err == nil:
		return n, nil
	case errors.Is(err, io.EOF):
		return n, io.EOF
	default:
		return n, fmt.Errorf("read the capability advertisement: %w", err)
	}
}
