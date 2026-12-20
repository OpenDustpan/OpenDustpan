package gitwire_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/internal/gitwire"
)

// wireRow is one hostile or valid exchange with the fake Git host.
type wireRow struct {
	name   string
	advert string
	answer string
	format gitwire.ObjectFormat
	// want is the error that Fetch must return. Nil is a fetch that works.
	want error
	// written is the largest number of bytes that the writer may hold. For
	// a fetch that works it is the exact number.
	written int
	// calls is the number of requests that the client must send.
	calls int
}

// advertRow returns a row that sends body as the capability advertisement
// to a request of format. A refused advertisement must stop the client
// before the second request.
func advertRow(name, body string, format gitwire.ObjectFormat, want error) wireRow {
	row := wireRow{
		name: name, advert: body, answer: packAnswer(minPack(format)), format: format, want: want,
		written: 0, calls: 1,
	}

	if want == nil {
		row.written, row.calls = len(minPack(format)), 2
	}

	return row
}

// answerRow returns a row that sends body as the answer to the command
// fetch of a SHA-1 request.
func answerRow(name, body string, want error, written int) wireRow {
	return formatAnswerRow(name, body, gitwire.SHA1, want, written)
}

func formatAnswerRow(name, body string, format gitwire.ObjectFormat, want error, written int) wireRow {
	return wireRow{
		name: name, advert: advertFor(format), answer: body, format: format, want: want, written: written, calls: 2,
	}
}

// errorClasses are the errors that a fetch from the fake Git host can
// return. Each error must be of exactly one class.
func errorClasses() []error {
	return []error{
		gitwire.ErrInvalid, gitwire.ErrProtocol, gitwire.ErrUnsupported, gitwire.ErrRemote, gitwire.ErrTooLarge,
		gitwire.ErrRedirect, gitwire.ErrStalled, io.ErrUnexpectedEOF,
	}
}

// assertClass fails the test when err is not of the class want and of no
// other class.
func assertClass(tb testing.TB, err, want error) {
	tb.Helper()

	if !errors.Is(err, want) {
		tb.Fatalf("Fetch = %v, want %v", err, want)
	}

	for _, class := range errorClasses() {
		if !errors.Is(want, class) && errors.Is(err, class) {
			tb.Fatalf("Fetch = %v, which is %v and also %v", err, want, class)
		}
	}
}

// runWireRows sends each row to the client.
func runWireRows(t *testing.T, rows []wireRow) {
	t.Helper()

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()

			doer := newFakeDoer(row.advert, row.answer)
			out := fetch(t, doer, requestFor(t, row.format))

			if got := len(doer.sentCalls()); got != row.calls {
				t.Errorf("the client sent %d requests, want %d", got, row.calls)
			}

			if row.want == nil {
				if out.err != nil || len(out.written) != row.written {
					t.Fatalf("Fetch = %v with %d bytes written, want no error and %d bytes", out.err,
						len(out.written), row.written)
				}

				return
			}

			assertClass(t, out.err, row.want)

			if len(out.written) > row.written {
				t.Fatalf("the writer got %d bytes, want at most %d", len(out.written), row.written)
			}
		})
	}
}

// upperPkt returns the pkt-line of s with its length in uppercase hex
// digits.
func upperPkt(s string) string {
	return strings.ToUpper(fmt.Sprintf("%04x", len(s)+4)) + s
}

// TestHostilePktLine sends bad pkt-lines straight at the pkt-line reader,
// in the answer to the command fetch and in the advertisement.
func TestHostilePktLine(t *testing.T) {
	t.Parallel()

	pack := minPack(gitwire.SHA1)
	section := pkt("packfile\n")
	full := len(pack)

	rows := make([]wireRow, 0, 128)
	rows = append(rows,
		answerRow("empty stream", "", io.ErrUnexpectedEOF, 0),
		answerRow("header of one byte", "0", io.ErrUnexpectedEOF, 0),
		answerRow("header of two bytes", "00", io.ErrUnexpectedEOF, 0),
		answerRow("header of three bytes", "000", io.ErrUnexpectedEOF, 0),
		answerRow("header of three bytes after a packet", section+"000", io.ErrUnexpectedEOF, 0),
		answerRow("header of one byte after the pack", section+band(1, pack)+"0", io.ErrUnexpectedEOF, full),
		answerRow("payload cut", section+band(1, pack)[:10], io.ErrUnexpectedEOF, 0),
		answerRow("payload of the section cut", section[:8], io.ErrUnexpectedEOF, 0),
		answerRow("largest length with a short payload", section+"fff0short", io.ErrUnexpectedEOF, 0),
		answerRow("length 0003", "0003", gitwire.ErrProtocol, 0),
		answerRow("length 0003 in the pack stream", section+"0003"+flush, gitwire.ErrProtocol, 0),
		answerRow("length ffff", section+"ffff"+strings.Repeat("x", 65531), gitwire.ErrProtocol, 0),
		answerRow("length fff1 with a full payload", section+"fff1"+strings.Repeat("\x01", 65517),
			gitwire.ErrProtocol, 0),
		answerRow("length fff1 with a short payload", section+"fff1short", gitwire.ErrProtocol, 0),
		answerRow("length FFFF in uppercase", section+"FFFF"+strings.Repeat("x", 65531), gitwire.ErrProtocol, 0),
		answerRow("data after the final flush", packAnswer(pack)+"x", gitwire.ErrProtocol, full),
		answerRow("a second flush", packAnswer(pack)+flush, gitwire.ErrProtocol, full),
		answerRow("a second answer after the flush", packAnswer(pack)+packAnswer(pack), gitwire.ErrProtocol, full),
		answerRow("response-end in the pack stream", section+band(1, pack)+responseEnd+flush, gitwire.ErrProtocol,
			full),
		answerRow("response-end in place of the flush", section+band(1, pack)+responseEnd, gitwire.ErrProtocol, full),
		answerRow("delimiter in the pack stream", section+band(1, pack)+delim+flush, gitwire.ErrProtocol, full),
		answerRow("empty data packet in the pack stream", section+band(1, pack)+"0004"+flush, gitwire.ErrProtocol,
			full),
		answerRow("empty data packet first in the pack stream", section+"0004"+band(1, pack)+flush,
			gitwire.ErrProtocol, 0),
		answerRow("uppercase hex length", upperPkt("packfile\n")+upperPkt("\x01"+packOf(40))+flush, nil, 40),
		answerRow("largest packet", section+band(1, packOf(maxData-1))+flush, nil, maxData-1),
		answerRow("two largest packets", section+strings.Repeat(band(1, packOf(maxData-1)), 2)+flush, nil,
			2*(maxData-1)),
		advertRow("advertisement: empty stream", "", gitwire.SHA1, io.ErrUnexpectedEOF),
		advertRow("advertisement: header of three bytes", "000", gitwire.SHA1, io.ErrUnexpectedEOF),
		advertRow("advertisement: payload cut", pkt("version 2\n")[:9], gitwire.SHA1, io.ErrUnexpectedEOF),
		advertRow("advertisement: length 0003", "0003", gitwire.SHA1, gitwire.ErrProtocol),
		advertRow("advertisement: length ffff", "ffff"+strings.Repeat("x", 65531), gitwire.SHA1, gitwire.ErrProtocol),
		advertRow("advertisement: length 0003 after the version", pkt("version 2\n")+"0003", gitwire.SHA1,
			gitwire.ErrProtocol),
		advertRow("advertisement: uppercase hex length",
			upperPkt("version 2\n")+upperPkt("fetch=shallow filter\n")+upperPkt("object-format=sha1\n")+flush,
			gitwire.SHA1, nil),
	)

	for _, length := range []string{"zzzz", "00g0", "+004", " 004", "0x04", "-001", "4\n00", "00 4", "\x00\x00\x00\x04"} {
		rows = append(rows,
			answerRow(fmt.Sprintf("length %q first", length), length+"packfile\n", gitwire.ErrProtocol, 0),
			answerRow(fmt.Sprintf("length %q in the pack stream", length), section+length+pack+flush,
				gitwire.ErrProtocol, 0),
			answerRow(fmt.Sprintf("length %q after the pack", length), section+band(1, pack)+length,
				gitwire.ErrProtocol, full),
			advertRow(fmt.Sprintf("advertisement: length %q", length), length+"version 2\n", gitwire.SHA1,
				gitwire.ErrProtocol),
		)
	}

	runWireRows(t, rows)
}

// manyCaps returns n capability lines with keys that differ, each with a
// value of size bytes.
func manyCaps(n, size int) []string {
	caps := make([]string, 0, n+1)
	caps = append(caps, "fetch=shallow")

	for i := range n - 1 {
		caps = append(caps, fmt.Sprintf("cap-%d=%s", i, strings.Repeat("v", size)))
	}

	return caps
}

// TestHostileAdvertisement sends bad capability advertisements straight at
// the reader of the advertisement.
func TestHostileAdvertisement(t *testing.T) {
	t.Parallel()

	service := pkt("# service=git-upload-pack\n") + flush
	oid := strings.Repeat("1", 40)
	refsV0 := pkt(oid+" HEAD\x00multi_ack thin-pack side-band-64k ofs-delta shallow agent=git/2.50.0\n") +
		pkt(oid+" refs/heads/main\n") + flush
	valid := advertFor(gitwire.SHA1)
	big := strings.Join(manyCaps(40, 2000), "\n")

	runWireRows(t, []wireRow{
		advertRow("version 0 list of refs", service+refsV0, gitwire.SHA1, gitwire.ErrUnsupported),
		advertRow("version 0 list of refs with no service line", refsV0, gitwire.SHA1, gitwire.ErrUnsupported),
		advertRow("version 1", service+pkt("version 1\n")+refsV0, gitwire.SHA1, gitwire.ErrUnsupported),
		advertRow("version 1 with no service line", pkt("version 1\n")+refsV0, gitwire.SHA1, gitwire.ErrUnsupported),
		advertRow("version 3", advertFor(gitwire.SHA1)[:4]+"version 3\n"+valid[14:], gitwire.SHA1,
			gitwire.ErrUnsupported),
		advertRow("version 2 with a space after it", pkt("version 2 \n")+flush, gitwire.SHA1, gitwire.ErrUnsupported),
		advertRow("version 2 with two line feeds", pkt("version 2\n\n")+flush, gitwire.SHA1, gitwire.ErrUnsupported),
		advertRow("a flush first", flush+valid, gitwire.SHA1, gitwire.ErrUnsupported),
		advertRow("a delimiter first", delim+valid, gitwire.SHA1, gitwire.ErrUnsupported),
		advertRow("an error line first", pkt("ERR access denied\n")+flush, gitwire.SHA1, gitwire.ErrRemote),
		advertRow("no fetch command", advert("agent=git/2.50.0", "ls-refs", "object-format=sha1"), gitwire.SHA1,
			gitwire.ErrUnsupported),
		advertRow("no capability", advert(), gitwire.SHA1, gitwire.ErrUnsupported),
		advertRow("fetch with no feature", advert("fetch", "object-format=sha1"), gitwire.SHA1, gitwire.ErrUnsupported),
		advertRow("fetch with an empty value", advert("fetch=", "object-format=sha1"), gitwire.SHA1,
			gitwire.ErrUnsupported),
		advertRow("fetch with no shallow", advert("fetch=filter wait-for-done", "object-format=sha1"), gitwire.SHA1,
			gitwire.ErrUnsupported),
		advertRow("fetch=shallowx", advert("fetch=shallowx", "object-format=sha1"), gitwire.SHA1,
			gitwire.ErrUnsupported),
		advertRow("fetch=xshallow", advert("fetch=xshallow filter"), gitwire.SHA1, gitwire.ErrUnsupported),
		advertRow("fetch=SHALLOW", advert("fetch=SHALLOW"), gitwire.SHA1, gitwire.ErrUnsupported),
		advertRow("shallow as a capability of its own", advert("fetch=filter", "shallow"), gitwire.SHA1,
			gitwire.ErrUnsupported),
		advertRow("FETCH in uppercase", advert("FETCH=shallow"), gitwire.SHA1, gitwire.ErrUnsupported),
		advertRow("SHA-256 repository for a SHA-1 request", advertFor(gitwire.SHA256), gitwire.SHA1,
			gitwire.ErrUnsupported),
		advertRow("SHA-1 repository for a SHA-256 request", advertFor(gitwire.SHA1), gitwire.SHA256,
			gitwire.ErrUnsupported),
		advertRow("no object format for a SHA-256 request", advert("fetch=shallow"), gitwire.SHA256,
			gitwire.ErrUnsupported),
		advertRow("unknown object format", advert("fetch=shallow", "object-format=md5"), gitwire.SHA1,
			gitwire.ErrUnsupported),
		advertRow("empty object format", advert("fetch=shallow", "object-format="), gitwire.SHA1,
			gitwire.ErrUnsupported),
		advertRow("object format with control characters", advert("fetch=shallow", "object-format=sha1\x1b[2J\r"),
			gitwire.SHA1, gitwire.ErrUnsupported),
		advertRow("capability twice", advert("fetch=shallow", "agent=a", "agent=b"), gitwire.SHA1, gitwire.ErrProtocol),
		advertRow("fetch twice", advert("fetch=filter", "fetch=shallow"), gitwire.SHA1, gitwire.ErrProtocol),
		advertRow("object format twice", advert("fetch=shallow", "object-format=sha256", "object-format=sha1"),
			gitwire.SHA1, gitwire.ErrProtocol),
		advertRow("key with a space", advert("fetch=shallow", "ser ver=1"), gitwire.SHA1, gitwire.ErrProtocol),
		advertRow("key with a dot", advert("fetch=shallow", "a.b"), gitwire.SHA1, gitwire.ErrProtocol),
		advertRow("key with a NUL", advert("fetch=shallow", "a\x00b=1"), gitwire.SHA1, gitwire.ErrProtocol),
		advertRow("key with an escape sequence", advert("fetch=shallow", "\x1b[31mred"), gitwire.SHA1,
			gitwire.ErrProtocol),
		advertRow("key that is not ASCII", advert("fetch=shallow", "clé=1"), gitwire.SHA1, gitwire.ErrProtocol),
		advertRow("empty key", advert("fetch=shallow", "=value"), gitwire.SHA1, gitwire.ErrProtocol),
		advertRow("empty line", advert("fetch=shallow", ""), gitwire.SHA1, gitwire.ErrProtocol),
		advertRow("empty data packet", pkt("version 2\n")+pkt("fetch=shallow\n")+"0004"+flush, gitwire.SHA1,
			gitwire.ErrProtocol),
		advertRow("key with a carriage return", advert("fetch=shallow", "agent\r=1"), gitwire.SHA1,
			gitwire.ErrProtocol),
		advertRow("delimiter in the list", pkt("version 2\n")+pkt("fetch=shallow\n")+delim+flush, gitwire.SHA1,
			gitwire.ErrProtocol),
		advertRow("response-end in place of the flush", pkt("version 2\n")+pkt("fetch=shallow\n")+responseEnd,
			gitwire.SHA1, gitwire.ErrProtocol),
		advertRow("257 capabilities", advert(manyCaps(257, 1)...), gitwire.SHA1, gitwire.ErrProtocol),
		advertRow("256 capabilities", advert(manyCaps(256, 1)...), gitwire.SHA1, nil),
		advertRow("more than 64 KiB with no flush", pkt("version 2\n")+pkt(big)+pkt(big), gitwire.SHA1,
			gitwire.ErrProtocol),
		advertRow("more than 64 KiB with a flush", advert(manyCaps(40, 2000)...), gitwire.SHA1, gitwire.ErrProtocol),
		advertRow("more than 64 KiB in one line", pkt("version 2\n")+pkt("fetch=shallow\n")+
			pkt("big="+strings.Repeat("v", 65000))+pkt("more="+strings.Repeat("v", 1000))+flush, gitwire.SHA1,
			gitwire.ErrProtocol),
		advertRow("less than 64 KiB", advert(manyCaps(30, 2000)...), gitwire.SHA1, nil),
		advertRow("service line", service+valid, gitwire.SHA1, nil),
		advertRow("service line with no line feed", pkt("# service=git-upload-pack")+flush+valid, gitwire.SHA1, nil),
		advertRow("lines with no line feed", pkt("version 2")+pkt("fetch=shallow")+flush, gitwire.SHA1, nil),
		advertRow("no object format for a SHA-1 request", advert("fetch=shallow"), gitwire.SHA1, nil),
		advertRow("SHA-256 repository for a SHA-256 request", advertFor(gitwire.SHA256), gitwire.SHA256, nil),
		advertRow("unknown capabilities", advert("fetch=shallow", "bundle-uri", "x_y-Z9=a=b=c \x00"), gitwire.SHA1,
			nil),
		advertRow("service git-receive-pack", pkt("# service=git-receive-pack\n")+flush+valid, gitwire.SHA1,
			gitwire.ErrProtocol),
		advertRow("service line with more text", pkt("# service=git-upload-pack x\n")+flush+valid, gitwire.SHA1,
			gitwire.ErrProtocol),
		advertRow("service line twice", service+service+valid, gitwire.SHA1, gitwire.ErrUnsupported),
		advertRow("service line with no flush", pkt("# service=git-upload-pack\n")+valid, gitwire.SHA1,
			gitwire.ErrProtocol),
		advertRow("service line and the end", pkt("# service=git-upload-pack\n"), gitwire.SHA1, io.ErrUnexpectedEOF),
		advertRow("service line and a flush and the end", service, gitwire.SHA1, io.ErrUnexpectedEOF),
		advertRow("no flush", strings.TrimSuffix(valid, flush), gitwire.SHA1, io.ErrUnexpectedEOF),
		advertRow("version line and the end", pkt("version 2\n"), gitwire.SHA1, io.ErrUnexpectedEOF),
		advertRow("byte after the flush", valid+"x", gitwire.SHA1, gitwire.ErrProtocol),
		advertRow("second flush", valid+flush, gitwire.SHA1, gitwire.ErrProtocol),
		advertRow("second advertisement after the flush", valid+valid, gitwire.SHA1, gitwire.ErrProtocol),
	})
}

// TestHostileContentType sends answers that do not have the content type of
// the smart HTTP transport. A "dumb" HTTP server answers the first request
// with a text file.
func TestHostileContentType(t *testing.T) {
	t.Parallel()

	dumb := strings.Repeat("1", 40) + "\trefs/heads/main\n"
	pack := minPack(gitwire.SHA1)

	for _, tc := range []struct {
		name       string
		advertType string
		advertBody string
		answerType string
		want       error
		calls      int
	}{
		{"dumb server", "text/plain; charset=utf-8", dumb, typeResult, gitwire.ErrUnsupported, 1},
		{"dumb server with a valid body", "text/plain", advertFor(gitwire.SHA1), typeResult, gitwire.ErrUnsupported, 1},
		{"no type", "", advertFor(gitwire.SHA1), typeResult, gitwire.ErrUnsupported, 1},
		{"type that does not parse", "application/", advertFor(gitwire.SHA1), typeResult, gitwire.ErrUnsupported, 1},
		{"HTML page", "text/html", "<html>sign in</html>", typeResult, gitwire.ErrUnsupported, 1},
		{
			"type of the result on the first answer", typeResult, advertFor(gitwire.SHA1), typeResult,
			gitwire.ErrUnsupported, 1,
		},
		{"type with a suffix", typeAdvert + "x", advertFor(gitwire.SHA1), typeResult, gitwire.ErrUnsupported, 1},
		{
			"type of receive-pack", "application/x-git-receive-pack-advertisement", advertFor(gitwire.SHA1), typeResult,
			gitwire.ErrUnsupported, 1,
		},
		{
			"result with the type of the advertisement", typeAdvert, advertFor(gitwire.SHA1), typeAdvert,
			gitwire.ErrUnsupported, 2,
		},
		{"result with no type", typeAdvert, advertFor(gitwire.SHA1), "", gitwire.ErrUnsupported, 2},
		{
			"result as a byte stream", typeAdvert, advertFor(gitwire.SHA1), "application/octet-stream",
			gitwire.ErrUnsupported, 2,
		},
		{
			"types with a parameter and uppercase", "Application/X-Git-Upload-Pack-Advertisement; charset=utf-8",
			advertFor(gitwire.SHA1), typeResult + ";q=1", nil, 2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			doer := newFakeDoer(tc.advertBody, packAnswer(pack))
			doer.advert.contentType = tc.advertType
			doer.answer.contentType = tc.answerType

			out := fetch(t, doer, requestFor(t, gitwire.SHA1))

			if got := len(doer.sentCalls()); got != tc.calls {
				t.Errorf("the client sent %d requests, want %d", got, tc.calls)
			}

			if tc.want == nil {
				if out.err != nil {
					t.Fatalf("Fetch = %v, want no error", out.err)
				}

				return
			}

			assertClass(t, out.err, tc.want)

			if len(out.written) != 0 {
				t.Fatalf("the writer got %d bytes of an answer with a wrong content type", len(out.written))
			}
		})
	}
}

// byteBands returns each byte of s as one side-band packet of stream 1.
func byteBands(s string) string {
	return bands(s, 1)
}

// shallowLines returns n valid lines of the shallow-info section.
func shallowLines(n int) string {
	var b strings.Builder

	for i := range n {
		b.WriteString(pkt(fmt.Sprintf("shallow %040x\n", i)))
	}

	return b.String()
}

// TestHostileFetchAnswer sends bad answers to the command fetch straight at
// the reader of the answer.
func TestHostileFetchAnswer(t *testing.T) {
	t.Parallel()

	pack := minPack(gitwire.SHA1)
	pack256 := minPack(gitwire.SHA256)
	full := len(pack)
	section := pkt("packfile\n")
	shallow := pkt("shallow-info\n")
	oid := strings.Repeat("c", 40)
	rest := delim + packAnswer(pack)

	rows := []wireRow{
		answerRow("pack", packAnswer(pack), nil, full),
		answerRow("section with no line feed", pkt("packfile")+band(1, pack)+flush, nil, full),
		answerRow("pack of version 3", packAnswer("PACK\x00\x00\x00\x03"+pack[8:]), nil, full),
		answerRow("pack byte by byte", section+byteBands(pack)+flush, nil, full),
		answerRow("progress between the pack packets",
			section+band(2, "Counting objects\r")+band(1, pack[:5])+band(2, "")+band(2, strings.Repeat("p", 60000))+
				band(1, pack[5:])+band(2, "done\n")+flush, nil, full),
		answerRow("progress of 1 MiB with the packet lengths", section+band(1, pack)+progressBytes(1<<20)+flush, nil,
			full),
		answerRow("progress above 1 MiB", section+band(1, pack)+progressBytes(1<<20+1)+flush, gitwire.ErrProtocol,
			full),
		answerRow("progress above 1 MiB with no flush", section+progressBytes(1<<20+1), gitwire.ErrProtocol, 0),
		answerRow("empty pack packets above 1 MiB", section+strings.Repeat(band(1, ""), (1<<20)/5+1)+band(1, pack)+
			flush, gitwire.ErrProtocol, 0),
		answerRow("shallow-info", shallow+pkt("shallow "+oid+"\n")+rest, nil, full),
		answerRow("shallow-info with no line", shallow+rest, nil, full),
		answerRow("shallow-info with unshallow", shallow+pkt("unshallow "+oid+"\n")+rest, gitwire.ErrProtocol, 0),
		answerRow("shallow-info with 1024 lines", shallow+shallowLines(1024)+rest, nil, full),
		answerRow("shallow-info with 1025 lines", shallow+shallowLines(1025)+rest, gitwire.ErrProtocol, 0),
		answerRow("shallow-info with 5000 lines and no end", shallow+shallowLines(5000), gitwire.ErrProtocol, 0),
		answerRow("shallow line with a short object ID", shallow+pkt("shallow "+oid[:39]+"\n")+rest,
			gitwire.ErrProtocol, 0),
		answerRow("shallow line with a long object ID", shallow+pkt("shallow "+oid+"c\n")+rest, gitwire.ErrProtocol, 0),
		answerRow("shallow line with a SHA-256 object ID", shallow+pkt("shallow "+strings.Repeat("c", 64)+"\n")+rest,
			gitwire.ErrProtocol, 0),
		answerRow("shallow line in uppercase hex", shallow+pkt("shallow "+strings.ToUpper(oid)+"\n")+rest,
			gitwire.ErrProtocol, 0),
		answerRow("shallow line that is not hex", shallow+pkt("shallow "+strings.Repeat("g", 40)+"\n")+rest,
			gitwire.ErrProtocol, 0),
		answerRow("shallow line with another word of the same length", shallow+pkt("deepen! "+oid+"\n")+rest,
			gitwire.ErrProtocol, 0),
		answerRow("unshallow x", shallow+pkt("unshallow x\n")+rest, gitwire.ErrProtocol, 0),
		answerRow("shallow line with no object ID", shallow+pkt("shallow \n")+rest, gitwire.ErrProtocol, 0),
		answerRow("shallow line with two spaces", shallow+pkt("shallow  "+oid[:39]+"\n")+rest, gitwire.ErrProtocol, 0),
		answerRow("shallow line with text after it", shallow+pkt("shallow "+oid+" x\n")+rest, gitwire.ErrProtocol, 0),
		answerRow("shallow line with two line feeds", shallow+pkt("shallow "+oid+"\n\n")+rest, gitwire.ErrProtocol, 0),
		answerRow("shallow line that is garbage", shallow+pkt("\x00\xff\x1b[2J")+rest, gitwire.ErrProtocol, 0),
		answerRow("empty shallow line", shallow+"0004"+rest, gitwire.ErrProtocol, 0),
		answerRow("error line in shallow-info", shallow+pkt("ERR no\n")+rest, gitwire.ErrProtocol, 0),
		answerRow("shallow-info with a flush and no delimiter", shallow+pkt("shallow "+oid+"\n")+flush+packAnswer(pack),
			gitwire.ErrProtocol, 0),
		answerRow("shallow-info with a response-end", shallow+responseEnd+packAnswer(pack), gitwire.ErrProtocol, 0),
		answerRow("shallow-info and the pack with no delimiter", shallow+pkt("shallow "+oid+"\n")+packAnswer(pack),
			gitwire.ErrProtocol, 0),
		answerRow("shallow-info and the end", shallow+pkt("shallow "+oid+"\n"), io.ErrUnexpectedEOF, 0),
		answerRow("shallow-info and a delimiter and the end", shallow+delim, io.ErrUnexpectedEOF, 0),
		answerRow("shallow-info twice", shallow+delim+shallow+rest, gitwire.ErrProtocol, 0),
		answerRow("shallow-info after the pack", packAnswer(pack)+shallow+delim, gitwire.ErrProtocol, full),
		answerRow("section acknowledgments", pkt("acknowledgments\n")+pkt("NAK\n")+rest, gitwire.ErrProtocol, 0),
		answerRow("section wanted-refs", pkt("wanted-refs\n")+pkt(oid+" refs/heads/main\n")+rest, gitwire.ErrProtocol,
			0),
		answerRow("section packfile-uris", pkt("packfile-uris\n")+pkt(oid+" https://evil.example/pack\n")+rest,
			gitwire.ErrProtocol, 0),
		answerRow("section packfile-uris after shallow-info", shallow+delim+pkt("packfile-uris\n")+rest,
			gitwire.ErrProtocol, 0),
		answerRow("unknown section", pkt("surprise\n")+rest, gitwire.ErrProtocol, 0),
		answerRow("section with control characters", pkt("pack\x1b[2Jfile\r\n")+band(1, pack)+flush,
			gitwire.ErrProtocol, 0),
		answerRow("section PACKFILE", pkt("PACKFILE\n")+band(1, pack)+flush, gitwire.ErrProtocol, 0),
		answerRow("section with a space", pkt("packfile \n")+band(1, pack)+flush, gitwire.ErrProtocol, 0),
		answerRow("empty section", "0004"+band(1, pack)+flush, gitwire.ErrProtocol, 0),
		answerRow("a flush first", flush, gitwire.ErrProtocol, 0),
		answerRow("a delimiter first", delim+packAnswer(pack), gitwire.ErrProtocol, 0),
		answerRow("a response-end first", responseEnd, gitwire.ErrProtocol, 0),
		answerRow("the pack with no section", band(1, pack)+flush, gitwire.ErrProtocol, 0),
		answerRow("an advertisement as the answer", advertFor(gitwire.SHA1), gitwire.ErrProtocol, 0),
		answerRow("band 0", section+band(0, pack)+flush, gitwire.ErrProtocol, 0),
		answerRow("band 4", section+band(4, pack)+flush, gitwire.ErrProtocol, 0),
		answerRow("band 255", section+band(255, pack)+flush, gitwire.ErrProtocol, 0),
		answerRow("band 4 after the pack", section+band(1, pack)+band(4, "x")+flush, gitwire.ErrProtocol, full),
		answerRow("pack with no band", section+pkt(pack)+flush, gitwire.ErrProtocol, 0),
		answerRow("band 3 with no text", section+band(3, "")+flush, gitwire.ErrRemote, 0),
		answerRow("band 3 after the pack", section+band(1, pack)+band(3, "fatal: early EOF\n")+flush,
			gitwire.ErrRemote, full),
		answerRow("error line after shallow-info", shallow+delim+pkt("ERR upload-pack: not our ref\n"),
			gitwire.ErrRemote, 0),
		answerRow("error line with no text", pkt("ERR "), gitwire.ErrRemote, 0),
		answerRow("ERR with no space", pkt("ERR"), gitwire.ErrProtocol, 0),
		answerRow("err in lowercase", pkt("err no\n"), gitwire.ErrProtocol, 0),
		answerRow("error line in the pack stream", section+pkt("ERR no\n")+flush, gitwire.ErrProtocol, 0),
		answerRow("bad pack signature", packAnswer("JUNK"+pack[4:]), gitwire.ErrProtocol, 0),
		answerRow("pack signature in lowercase", packAnswer("pack"+pack[4:]), gitwire.ErrProtocol, 0),
		answerRow("bad pack signature byte by byte", section+byteBands("PACX"+pack[4:])+flush, gitwire.ErrProtocol, 3),
		answerRow("bad first byte, byte by byte", section+byteBands("XACK"+pack[4:])+flush, gitwire.ErrProtocol, 0),
		answerRow("bad second byte in the second packet", section+band(1, "P")+band(1, "X"+pack[2:])+flush,
			gitwire.ErrProtocol, 1),
		answerRow("pack version 0", packAnswer("PACK\x00\x00\x00\x00"+pack[8:]), gitwire.ErrProtocol, 0),
		answerRow("pack version 1", packAnswer("PACK\x00\x00\x00\x01"+pack[8:]), gitwire.ErrProtocol, 0),
		answerRow("pack version 4", packAnswer("PACK\x00\x00\x00\x04"+pack[8:]), gitwire.ErrProtocol, 0),
		answerRow("pack version 2 in the wrong byte order", packAnswer("PACK\x02\x00\x00\x00"+pack[8:]),
			gitwire.ErrProtocol, 0),
		answerRow("pack version 0x01000002", packAnswer("PACK\x01\x00\x00\x02"+pack[8:]), gitwire.ErrProtocol, 0),
		answerRow("pack version 1 byte by byte", section+byteBands("PACK\x00\x00\x00\x01"+pack[8:])+flush,
			gitwire.ErrProtocol, 7),
		answerRow("pack version 4 byte by byte", section+byteBands("PACK\x00\x00\x00\x04"+pack[8:])+flush,
			gitwire.ErrProtocol, 7),
		answerRow("pack version 4 split in two", section+band(1, "PACK\x00\x00")+band(1, "\x00\x04"+pack[8:])+flush,
			gitwire.ErrProtocol, 6),
		answerRow("no pack", section+flush, gitwire.ErrProtocol, 0),
		answerRow("only progress", section+band(2, "nothing\n")+flush, gitwire.ErrProtocol, 0),
		answerRow("pack of the signature only", packAnswer("PACK"), gitwire.ErrProtocol, 4),
		answerRow("pack of 7 bytes", packAnswer(pack[:7]), gitwire.ErrProtocol, 7),
		answerRow("pack of the header only", packAnswer(pack[:12]), gitwire.ErrProtocol, 12),
		answerRow("pack one byte short", packAnswer(pack[:full-1]), gitwire.ErrProtocol, full-1),
		answerRow("pack one byte short, byte by byte", section+byteBands(pack[:full-1])+flush, gitwire.ErrProtocol,
			full-1),
		formatAnswerRow("SHA-256 pack", packAnswer(pack256), gitwire.SHA256, nil, len(pack256)),
		formatAnswerRow("SHA-256 pack one byte short", packAnswer(pack256[:len(pack256)-1]), gitwire.SHA256,
			gitwire.ErrProtocol, len(pack256)-1),
		formatAnswerRow("SHA-256 pack with a SHA-1 trailer", packAnswer(pack), gitwire.SHA256, gitwire.ErrProtocol,
			full),
		formatAnswerRow("SHA-256 shallow-info", shallow+pkt("shallow "+strings.Repeat("c", 64)+"\n")+delim+
			packAnswer(pack256), gitwire.SHA256, nil, len(pack256)),
		formatAnswerRow("SHA-256 shallow line with a SHA-1 object ID", shallow+pkt("shallow "+oid+"\n")+delim+
			packAnswer(pack256), gitwire.SHA256, gitwire.ErrProtocol, 0),
		answerRow("no final flush", section+band(1, pack), io.ErrUnexpectedEOF, full),
		answerRow("no final flush after progress", section+band(1, pack)+band(2, "x"), io.ErrUnexpectedEOF, full),
		answerRow("section and the end", section, io.ErrUnexpectedEOF, 0),
		answerRow("pack cut in a packet", section+band(1, pack)+band(1, pack)[:20], io.ErrUnexpectedEOF, full),
	}

	runWireRows(t, rows)
}

// TestHostileRemoteMessage checks that a message of the Git host reaches
// the caller with no control character and with a bounded length, on the
// error line and on the error stream.
func TestHostileRemoteMessage(t *testing.T) {
	t.Parallel()

	hostile := "upload-pack:\r\n\x1b[31m not our ref\x00\x07\u202e\u2028 " + strings.Repeat("A", 5000)
	pack := minPack(gitwire.SHA1)

	for _, tc := range []struct {
		name   string
		answer string
	}{
		{"error line", pkt("ERR " + hostile + "\n")},
		{"error line after shallow-info", pkt("shallow-info\n") + delim + pkt("ERR "+hostile)},
		{"error stream", pkt("packfile\n") + band(3, hostile+"\n") + flush},
		{"error stream after a part of the pack", pkt("packfile\n") + band(1, pack) + band(3, hostile)},
		{"error stream of the largest packet", pkt("packfile\n") + band(3, strings.Repeat("\x1b[2J\n", 13103))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			out := fetch(t, newFakeDoer(advertFor(gitwire.SHA1), tc.answer), requestFor(t, gitwire.SHA1))

			assertClass(t, out.err, gitwire.ErrRemote)
			assertClean(t, out.err, 512)

			if tc.name != "error stream of the largest packet" &&
				!strings.Contains(out.err.Error(), "upload-pack:[31m not our ref AAAA") {
				t.Fatalf("the error %q does not hold the cleaned message of the Git host", out.err)
			}
		})
	}
}

// TestHostileProtocolText checks that an error for a bad answer repeats no
// control character of the answer and is short.
func TestHostileProtocolText(t *testing.T) {
	t.Parallel()

	evil := "\x1b[2J\r\nINFO forged" + strings.Repeat("\u202e", 3000)

	for _, tc := range []struct {
		name   string
		advert string
		answer string
		format gitwire.ObjectFormat
	}{
		{"section name", advertFor(gitwire.SHA1), pkt(evil + "\n"), gitwire.SHA1},
		{"object format", advert("fetch=shallow", "object-format="+evil), "", gitwire.SHA1},
		{"capability key", advert("fetch=shallow", evil), "", gitwire.SHA1},
		{
			"capability key twice", advert("fetch=shallow", strings.Repeat("k", 60000), strings.Repeat("k", 60000)), "",
			gitwire.SHA1,
		},
		{"first line", pkt(evil), "", gitwire.SHA1},
		{"shallow line", advertFor(gitwire.SHA1), pkt("shallow-info\n") + pkt("shallow "+evil), gitwire.SHA1},
		{"stream code", advertFor(gitwire.SHA1), pkt("packfile\n") + pkt(evil), gitwire.SHA1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			out := fetch(t, newFakeDoer(tc.advert, tc.answer), requestFor(t, tc.format))
			if out.err == nil {
				t.Fatal("Fetch = no error for a bad answer")
			}

			assertClean(t, out.err, 512)

			if strings.Contains(out.err.Error(), "forged\n") || strings.Contains(out.err.Error(), "\u202e") {
				t.Fatalf("the error %q repeats hidden characters of the Git host", out.err)
			}
		})
	}
}

// TestPackLimit checks the byte limit of the request at its edge.
func TestPackLimit(t *testing.T) {
	t.Parallel()

	const limit = 100

	section := pkt("packfile\n")

	for _, tc := range []struct {
		name    string
		answer  string
		want    error
		written int
	}{
		{"pack at the limit", packAnswer(packOf(limit)), nil, limit},
		{"pack at the limit, byte by byte", section + byteBands(packOf(limit)) + flush, nil, limit},
		{"pack one byte below the limit", packAnswer(packOf(limit - 1)), nil, limit - 1},
		{"pack one byte above the limit", packAnswer(packOf(limit + 1)), gitwire.ErrTooLarge, 0},
		{
			"pack one byte above the limit, byte by byte", section + byteBands(packOf(limit+1)) + flush,
			gitwire.ErrTooLarge, limit,
		},
		{
			"second packet goes above the limit", section + band(1, packOf(60)) + band(1, packOf(41)) + flush,
			gitwire.ErrTooLarge, 60,
		},
		{
			"one byte after a pack at the limit", section + band(1, packOf(limit)) + band(1, "x") + flush,
			gitwire.ErrTooLarge, limit,
		},
		{"largest packet", section + band(1, packOf(maxData-1)) + flush, gitwire.ErrTooLarge, 0},
		{
			"pack above the limit with no flush", section + band(1, packOf(limit)) + band(1, "x"), gitwire.ErrTooLarge,
			limit,
		},
		{"bad pack above the limit", section + band(1, strings.Repeat("x", limit+1)) + flush, gitwire.ErrTooLarge, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req := requestFor(t, gitwire.SHA1)
			req.MaxPack = limit

			out := fetch(t, newFakeDoer(advertFor(gitwire.SHA1), tc.answer), req)

			if tc.want == nil {
				if out.err != nil || len(out.written) != tc.written {
					t.Fatalf("Fetch = %v with %d bytes written, want no error and %d bytes", out.err,
						len(out.written), tc.written)
				}

				return
			}

			assertClass(t, out.err, tc.want)

			if len(out.written) > tc.written {
				t.Fatalf("the writer got %d bytes, want at most %d", len(out.written), tc.written)
			}
		})
	}
}

// TestPackLimitOfOneByte checks that the smallest limit refuses every pack
// and writes no byte.
func TestPackLimitOfOneByte(t *testing.T) {
	t.Parallel()

	req := requestFor(t, gitwire.SHA1)
	req.MaxPack = 1

	out := fetch(t, newFakeDoer(advertFor(gitwire.SHA1), packAnswer(minPack(gitwire.SHA1))), req)

	assertClass(t, out.err, gitwire.ErrTooLarge)

	if len(out.written) != 0 {
		t.Fatalf("the writer got %d bytes", len(out.written))
	}
}

var errDiskFull = errors.New("the disk is full")

// failingWriter takes room bytes and then returns errDiskFull.
type failingWriter struct {
	room int
	got  int
}

func (w *failingWriter) Write(p []byte) (int, error) {
	if w.got+len(p) > w.room {
		return 0, errDiskFull
	}

	w.got += len(p)

	return len(p), nil
}

// TestWriterError checks that the error of the writer of the pack reaches
// the caller, and that the client writes no more after it.
func TestWriterError(t *testing.T) {
	t.Parallel()

	pack := packOf(1000)

	for _, room := range []int{0, 1, 99, 100, 999} {
		t.Run(fmt.Sprintf("room for %d bytes", room), func(t *testing.T) {
			t.Parallel()

			client := newClient(
				t,
				clientOf(newFakeDoer(advertFor(gitwire.SHA1), pkt("packfile\n")+bands(pack, 100)+flush)),
			)
			w := &failingWriter{room: room, got: 0}

			res, err := client.Fetch(t.Context(), requestFor(t, gitwire.SHA1), w)
			if !errors.Is(err, errDiskFull) {
				t.Fatalf("Fetch = %v, want the error of the writer", err)
			}

			assertNoSecret(t, err)

			if res.Size != 0 || res.SHA256 != "" {
				t.Fatalf("Fetch = %+v with an error, want the zero result", res)
			}

			if want := room / 100 * 100; w.got != want {
				t.Fatalf("the writer took %d bytes, want %d", w.got, want)
			}
		})
	}
}

// TestHostileRequest sends requests that the client must refuse before it
// sends a byte: the Doer must get no call.
func TestHostileRequest(t *testing.T) {
	t.Parallel()

	other := testCredential(t, "evil.example.com")
	withPort := testCredential(t, fakeHost+":443")
	suffix := testCredential(t, fakeHost+".evil.example")

	for _, tc := range []struct {
		name   string
		mutate func(r *gitwire.Request)
	}{
		{"http URL", func(r *gitwire.Request) { r.Repository = "http://" + fakeHost + "/acme/infra.git" }},
		{"git URL", func(r *gitwire.Request) { r.Repository = "git://" + fakeHost + "/acme/infra.git" }},
		{"ssh URL", func(r *gitwire.Request) { r.Repository = "ssh://" + fakeHost + "/acme/infra.git" }},
		{"file URL", func(r *gitwire.Request) { r.Repository = "file:///etc/passwd" }},
		{"scp form", func(r *gitwire.Request) { r.Repository = "git@" + fakeHost + ":acme/infra.git" }},
		{"no scheme", func(r *gitwire.Request) { r.Repository = fakeHost + "/acme/infra.git" }},
		{"scheme only", func(r *gitwire.Request) { r.Repository = "//" + fakeHost + "/acme/infra.git" }},
		{"path only", func(r *gitwire.Request) { r.Repository = "/acme/infra.git" }},
		{"empty URL", func(r *gitwire.Request) { r.Repository = "" }},
		{"URL with a user name and a password", func(r *gitwire.Request) {
			r.Repository = fakecred.URL("https", "user", "pass", fakeHost, "/acme/infra.git")
		}},
		{"URL with a user name", func(r *gitwire.Request) { r.Repository = "https://user@" + fakeHost + "/acme" }},
		{"URL with an empty user name", func(r *gitwire.Request) { r.Repository = "https://@" + fakeHost + "/acme" }},
		{"URL with a query", func(r *gitwire.Request) { r.Repository = fakeRepo + "?service=git-receive-pack" }},
		{"URL with an empty query", func(r *gitwire.Request) { r.Repository = fakeRepo + "?" }},
		{"URL with a fragment", func(r *gitwire.Request) { r.Repository = fakeRepo + "#main" }},
		{"URL with an empty fragment", func(r *gitwire.Request) { r.Repository = fakeRepo + "#" }},
		{"empty host", func(r *gitwire.Request) { r.Repository = "https:///acme/infra.git" }},
		{"opaque URL", func(r *gitwire.Request) { r.Repository = "https:acme/infra.git" }},
		{"empty host and no credential", func(r *gitwire.Request) {
			r.Repository, r.Credential = "https:///acme/infra.git", nil
		}},
		{"opaque URL and no credential", func(r *gitwire.Request) {
			r.Repository, r.Credential = "https:acme/infra.git", nil
		}},
		{"http URL and no credential", func(r *gitwire.Request) {
			r.Repository, r.Credential = "http://"+fakeHost+"/acme/infra.git", nil
		}},
		{"URL with a line feed", func(r *gitwire.Request) { r.Repository = fakeRepo + "\n" }},
		{"URL with a space in the host", func(r *gitwire.Request) { r.Repository = "https://git example.com/a" }},
		{"URL with a bad escape", func(r *gitwire.Request) { r.Repository = fakeRepo + "/%zz" }},
		{"commit that is not hex", func(r *gitwire.Request) { r.Commit = strings.Repeat("g", 40) }},
		{"commit in uppercase", func(r *gitwire.Request) { r.Commit = strings.Repeat("A", 40) }},
		{"empty commit", func(r *gitwire.Request) { r.Commit = "" }},
		{"commit of 39 digits", func(r *gitwire.Request) { r.Commit = strings.Repeat("a", 39) }},
		{"commit of 41 digits", func(r *gitwire.Request) { r.Commit = strings.Repeat("a", 41) }},
		{"SHA-256 commit with the format SHA-1", func(r *gitwire.Request) { r.Commit = strings.Repeat("a", 64) }},
		{"SHA-1 commit with the format SHA-256", func(r *gitwire.Request) { r.Format = gitwire.SHA256 }},
		{"commit with a line feed", func(r *gitwire.Request) { r.Commit = strings.Repeat("a", 39) + "\n" }},
		{"commit with a line feed and a command", func(r *gitwire.Request) {
			r.Commit = strings.Repeat("a", 20) + "\nwant " + strings.Repeat("b", 14)
		}},
		{"commit with a space", func(r *gitwire.Request) { r.Commit = strings.Repeat("a", 39) + " " }},
		{"ref name as the commit", func(r *gitwire.Request) { r.Commit = "refs/heads/main" }},
		{"unknown format", func(r *gitwire.Request) { r.Format = "md5" }},
		{"empty format", func(r *gitwire.Request) { r.Format = "" }},
		{"format in uppercase", func(r *gitwire.Request) { r.Format = "SHA1" }},
		{"MaxPack 0", func(r *gitwire.Request) { r.MaxPack = 0 }},
		{"MaxPack -1", func(r *gitwire.Request) { r.MaxPack = -1 }},
		{"smallest MaxPack", func(r *gitwire.Request) { r.MaxPack = -1 << 63 }},
		{"credential for another host", func(r *gitwire.Request) { r.Credential = other }},
		{"credential for the host with a port", func(r *gitwire.Request) { r.Credential = withPort }},
		{"credential for a host with the same start", func(r *gitwire.Request) { r.Credential = suffix }},
		{"zero credential", func(r *gitwire.Request) { r.Credential = new(gitwire.Credential) }},
		{"credential for the host with no port", func(r *gitwire.Request) {
			r.Repository = "https://" + fakeHost + ":8443/acme/infra.git"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			doer := newFakeDoer(advertFor(gitwire.SHA1), packAnswer(minPack(gitwire.SHA1)))
			req := requestFor(t, gitwire.SHA1)
			tc.mutate(&req)

			out := fetch(t, doer, req)

			assertClass(t, out.err, gitwire.ErrInvalid)

			if calls := doer.sentCalls(); len(calls) != 0 {
				t.Fatalf("the client sent %s %s for a request that is not valid", calls[0].method, calls[0].url)
			}

			if len(out.written) != 0 {
				t.Fatalf("the writer got %d bytes", len(out.written))
			}
		})
	}
}

// TestNewClientRefusesBadValues checks the constructor of the client.
func TestNewClientRefusesBadValues(t *testing.T) {
	t.Parallel()

	if c, err := gitwire.NewClient(nil, 0); !errors.Is(err, gitwire.ErrInvalid) || c != nil {
		t.Fatalf("NewClient with no Doer = %v, %v, want ErrInvalid", c, err)
	}

	if c, err := gitwire.NewClient(http.DefaultClient, -1); !errors.Is(err, gitwire.ErrInvalid) || c != nil {
		t.Fatalf("NewClient with a negative idle time = %v, %v, want ErrInvalid", c, err)
	}

	if _, err := gitwire.NewClient(http.DefaultClient, 1); err != nil {
		t.Fatalf("NewClient with the smallest idle time = %v", err)
	}
}

// TestRequestBody checks the exact bytes of the two requests with the fake
// Git host: the client sends the capabilities that the host has, and no
// other.
func TestRequestBody(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		advert string
		format gitwire.ObjectFormat
		caps   string
	}{
		{
			"agent and object format", advertFor(gitwire.SHA1), gitwire.SHA1,
			pkt("agent=opendustpan\n") + pkt("object-format=sha1\n"),
		},
		{
			"SHA-256 host", advertFor(gitwire.SHA256), gitwire.SHA256,
			pkt("agent=opendustpan\n") + pkt("object-format=sha256\n"),
		},
		{"no agent and no object format", advert("fetch=shallow"), gitwire.SHA1, ""},
		{"agent only", advert("agent", "fetch=shallow"), gitwire.SHA1, pkt("agent=opendustpan\n")},
		{
			"object format only", advert("fetch=shallow", "object-format=sha1"), gitwire.SHA1,
			pkt("object-format=sha1\n"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			doer := newFakeDoer(tc.advert, packAnswer(minPack(tc.format)))

			if out := fetch(t, doer, requestFor(t, tc.format)); out.err != nil {
				t.Fatal(out.err)
			}

			want := pkt("command=fetch\n") + tc.caps + delim + pkt("no-progress\n") + pkt("ofs-delta\n") +
				pkt("want "+commitOf(tc.format)+"\n") + pkt("deepen 1\n") + pkt("done\n") + flush

			checkSentCalls(t, doer.sentCalls(), want)
		})
	}
}

// checkSentCalls checks the two requests that the fake Git host got, and
// the body of the second one.
func checkSentCalls(t *testing.T, calls []sent, want string) {
	t.Helper()

	if len(calls) != 2 {
		t.Fatalf("the client sent %d requests, want 2", len(calls))
	}

	if calls[0].method != http.MethodGet || calls[0].url != fakeRepo+"/info/refs?service=git-upload-pack" ||
		len(calls[0].body) != 0 {
		t.Errorf("first request = %s %s with %d bytes", calls[0].method, calls[0].url, len(calls[0].body))
	}

	if calls[1].method != http.MethodPost || calls[1].url != fakeRepo+"/git-upload-pack" {
		t.Errorf("second request = %s %s", calls[1].method, calls[1].url)
	}

	if string(calls[1].body) != want {
		t.Errorf("request body = %q, want %q", calls[1].body, want)
	}
}

// progressBytes returns progress packets of n bytes in all, with the length
// and the stream code of each packet. n is at least 5.
func progressBytes(n int) string {
	var b strings.Builder

	for n > 0 {
		size := min(n, 4+1+60000)
		if rest := n - size; rest > 0 && rest < 5 {
			size -= 5
		}

		b.WriteString(band(2, strings.Repeat("p", size-5)))
		n -= size
	}

	return b.String()
}
