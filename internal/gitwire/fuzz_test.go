package gitwire_test

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"opendustpan.org/opendustpan/internal/gitwire"
)

// fuzzMaxPack is the byte limit of the fuzz targets. It is small, so that
// the fuzzer can reach the limit.
const fuzzMaxPack = 4096

// seedAdverts returns advertisements for the seed corpus: the valid ones and
// one of each hostile shape.
func seedAdverts() []string {
	service := pkt("# service=git-upload-pack\n") + flush
	oid := strings.Repeat("1", 40)

	return []string{
		advertFor(gitwire.SHA1),
		advertFor(gitwire.SHA256),
		service + advertFor(gitwire.SHA1),
		advert("fetch=shallow"),
		advert(),
		advert("fetch=filter"),
		advert("fetch=shallowx", "object-format=sha1"),
		advert("fetch=shallow", "agent=a", "agent=b"),
		advert("fetch=shallow", "a b=1"),
		advert("fetch=shallow", "object-format=md5"),
		advert(manyCaps(257, 1)...),
		advert(manyCaps(40, 2000)...),
		service + pkt(oid+" HEAD\x00multi_ack side-band-64k shallow\n") + pkt(oid+" refs/heads/main\n") + flush,
		pkt("version 1\n") + flush,
		pkt("# service=git-receive-pack\n") + flush + advertFor(gitwire.SHA1),
		pkt("# service=git-upload-pack\n") + advertFor(gitwire.SHA1),
		strings.TrimSuffix(advertFor(gitwire.SHA1), flush),
		advertFor(gitwire.SHA1) + "x",
		pkt("ERR access denied\n"),
		"", "0", "000", "zzzz", "0003", "0004", "0002", "ffff", "fff0", flush, delim,
		"FFF0" + strings.Repeat("a", 100),
		oid + "\trefs/heads/main\n",
	}
}

// seedAnswers returns answers to the command fetch for the seed corpus: the
// valid ones and one of each hostile shape.
func seedAnswers() []string {
	pack := minPack(gitwire.SHA1)
	pack256 := minPack(gitwire.SHA256)
	section := pkt("packfile\n")
	shallow := pkt("shallow-info\n")
	oid := strings.Repeat("c", 40)

	return []string{
		packAnswer(pack),
		packAnswer(pack256),
		packAnswer(packOf(fuzzMaxPack)),
		packAnswer(packOf(fuzzMaxPack + 1)),
		section + byteBands(pack) + flush,
		section + band(2, "progress\r") + band(1, pack) + band(2, "done\n") + flush,
		shallow + pkt("shallow "+oid+"\n") + delim + packAnswer(pack),
		shallow + pkt("shallow "+strings.Repeat("c", 64)+"\n") + delim + packAnswer(pack256),
		shallow + pkt("unshallow "+oid+"\n") + delim + packAnswer(pack),
		shallow + pkt("shallow XYZ\n") + delim + packAnswer(pack),
		shallow + shallowLines(1025) + delim + packAnswer(pack),
		shallow + flush + packAnswer(pack),
		shallow + delim + shallow + delim + packAnswer(pack),
		pkt("ERR upload-pack: not our ref " + oid + "\n"),
		pkt("ERR \x1b[31m\r\n" + strings.Repeat("A", 5000)),
		section + band(3, "fatal: \x1b[2J the remote end hung up\n") + flush,
		section + band(0, pack) + flush,
		section + band(4, pack) + flush,
		section + band(255, pack) + flush,
		section + pkt(pack) + flush,
		pkt("acknowledgments\n") + pkt("NAK\n") + delim + packAnswer(pack),
		pkt("wanted-refs\n") + pkt(oid+" refs/heads/main\n") + delim + packAnswer(pack),
		pkt("packfile-uris\n") + pkt(oid+" https://example.com/p\n") + delim + packAnswer(pack),
		pkt("surprise\n") + flush,
		packAnswer("JUNK" + pack[4:]),
		section + byteBands("PACX"+pack[4:]) + flush,
		packAnswer("PACK\x00\x00\x00\x01" + pack[8:]),
		packAnswer("PACK\x00\x00\x00\x03" + pack[8:]),
		packAnswer("PACK\x00\x00\x00\x04" + pack[8:]),
		packAnswer(pack[:31]),
		packAnswer(pack[:12]),
		section + flush,
		section + band(1, pack),
		section + band(1, pack) + responseEnd + flush,
		section + band(1, pack) + delim + flush,
		section + band(1, pack) + "0004" + flush,
		packAnswer(pack) + "x",
		packAnswer(pack) + packAnswer(pack),
		upperPkt("packfile\n") + upperPkt("\x01"+packOf(40)) + flush,
		"", "0", "000", "zzzz", "00g0", "+004", " 004", "0x04", "0003", "0004", "ffff", "fff1short", flush, delim,
		responseEnd,
		section + "fff0" + strings.Repeat("\x01", 100),
	}
}

// allowedFuzzErrors are the errors that a fetch of a valid request from a
// Git host with no network can return.
func allowedFuzzErrors() []error {
	return []error{
		gitwire.ErrProtocol, gitwire.ErrUnsupported, gitwire.ErrRemote, gitwire.ErrTooLarge, io.ErrUnexpectedEOF,
	}
}

// fuzzFetch runs one fetch of format with the two answers, read with the
// reader that wrap returns, and checks the rules that hold for each input.
func fuzzFetch(t *testing.T, format gitwire.ObjectFormat, advertBody, answer []byte,
	wrap func(io.Reader) io.Reader,
) outcome {
	t.Helper()

	doer := newFakeDoer("", "")
	doer.advert.body = func() io.Reader { return wrap(bytes.NewReader(advertBody)) }
	doer.answer.body = func() io.Reader { return wrap(bytes.NewReader(answer)) }

	req := requestFor(t, format)
	req.MaxPack = fuzzMaxPack

	// fetch checks the secret, the zero result, the size, the hash, the
	// signature and the byte limit.
	out := fetch(t, doer, req)
	if out.err == nil {
		if smallest := packHeaderLen + trailerOf(format); len(out.written) < smallest {
			t.Fatalf("Fetch took a pack of %d bytes, less than %d", len(out.written), smallest)
		}

		if v := out.written[7]; out.written[4]|out.written[5]|out.written[6] != 0 || (v != 2 && v != 3) {
			t.Fatalf("Fetch took a pack with the version bytes %x", out.written[4:8])
		}

		return out
	}

	assertClean(t, out.err, 512)

	matches := 0

	for _, allowed := range allowedFuzzErrors() {
		if errors.Is(out.err, allowed) {
			matches++
		}
	}

	if matches != 1 {
		t.Fatalf("Fetch = %v (%T), which is %d of the errors of the package, want 1", out.err, out.err, matches)
	}

	if calls := doer.sentCalls(); len(calls) == 2 && !bytes.HasSuffix(calls[1].body, []byte("done\n"+flush)) {
		t.Fatalf("the request body %q does not end the negotiation", calls[1].body)
	}

	return out
}

// checkExchange runs the exchange for each object format. It reads each
// answer in one piece and byte by byte: the result must be the same.
func checkExchange(t *testing.T, advertBody, answer []byte) {
	t.Helper()

	for _, format := range []gitwire.ObjectFormat{gitwire.SHA1, gitwire.SHA256} {
		whole := fuzzFetch(t, format, advertBody, answer, func(r io.Reader) io.Reader { return r })
		single := fuzzFetch(t, format, advertBody, answer, iotest.OneByteReader)

		if !bytes.Equal(whole.written, single.written) || (whole.err == nil) != (single.err == nil) ||
			(whole.err != nil && whole.err.Error() != single.err.Error()) {
			t.Fatalf("format %s: one read gives %v with %d bytes, byte by byte gives %v with %d bytes", format,
				whole.err, len(whole.written), single.err, len(single.written))
		}
	}
}

// FuzzAdvertisement sends data as the capability advertisement.
func FuzzAdvertisement(f *testing.F) {
	for _, seed := range seedAdverts() {
		f.Add([]byte(seed))
	}

	answer256 := []byte(packAnswer(minPack(gitwire.SHA256)))

	f.Fuzz(func(t *testing.T, data []byte) {
		checkExchange(t, data, answer256)
	})
}

// FuzzFetchAnswer sends data as the answer to the command fetch, after an
// advertisement that is valid for each object format in turn.
func FuzzFetchAnswer(f *testing.F) {
	for _, seed := range seedAnswers() {
		f.Add([]byte(seed))
	}

	adverts := [][]byte{[]byte(advertFor(gitwire.SHA1)), []byte(advertFor(gitwire.SHA256))}

	f.Fuzz(func(t *testing.T, data []byte) {
		for _, advertBody := range adverts {
			checkExchange(t, advertBody, data)
		}
	})
}

// FuzzExchange sends the two answers of the Git host.
func FuzzExchange(f *testing.F) {
	adverts, answers := seedAdverts(), seedAnswers()

	for i, answer := range answers {
		f.Add([]byte(adverts[i%4]), []byte(answer))
	}

	for _, advertBody := range adverts {
		f.Add([]byte(advertBody), []byte(answers[0]))
	}

	f.Fuzz(func(t *testing.T, advertBody, answer []byte) {
		checkExchange(t, advertBody, answer)
	})
}
