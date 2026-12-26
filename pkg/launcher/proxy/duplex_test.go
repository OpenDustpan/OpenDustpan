package proxy_test

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"

	"opendustpan.org/opendustpan/pkg/launcher/proxy"
)

// earlyAnswer answers with its headers, and with the bytes of early, before it reads
// the body of the request. It ends its answer with the number of bytes that it read.
func earlyAnswer(early string, got chan<- int64) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// HTTP/2 has no such call, and needs none.
		err := http.NewResponseController(w).EnableFullDuplex()
		if err != nil && !errors.Is(err, http.ErrNotSupported) {
			panic(http.ErrAbortHandler)
		}

		write(w, early)
		flush(w)

		n, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			n = -1
		}

		got <- n

		write(w, "end")
	}
}

// unsized hides the size of a reader, so that a client sends it in chunks.
type unsized struct{ io.Reader }

// TestUploadAfterAnEarlyAnswer checks that a host that answers before it read the
// request still gets the whole body. It uses the real clock, because the server holds
// a lock on the body, and a fake clock does not move while a goroutine waits for one.
//
// Guard under test: EnableFullDuplex in relay.
func TestUploadAfterAnEarlyAnswer(t *testing.T) {
	t.Parallel()

	headers, bytes := "", strings.Repeat("x", slowPart)

	for _, tc := range []struct {
		name      string
		early     string
		hostHTTP1 bool
		chunked   bool
		proto     protocol
	}{
		{"headers, HTTP/2 host", headers, false, false, http1},
		{"headers, HTTP/2 host, chunked", headers, false, true, http1},
		{"headers, HTTP/1.1 host", headers, true, false, http1},
		{"headers, HTTP/1.1 host, chunked", headers, true, true, http1},
		{"bytes, HTTP/2 host", bytes, false, false, http1},
		{"bytes, HTTP/2 host, chunked", bytes, false, true, http1},
		{"bytes, HTTP/1.1 host", bytes, true, false, http1},
		{"headers, HTTP/2 host and client", headers, false, false, http2},
		{"bytes, HTTP/2 client", bytes, true, true, http2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			const size = 1 << 20

			got := make(chan int64, 1)
			e := newPipeEnv(t, withHandler(earlyAnswer(tc.early, got)), func(o *options) { o.http1 = tc.hostHTTP1 })

			var body io.Reader = strings.NewReader(strings.Repeat("u", size))
			if tc.chunked {
				body = unsized{body}
			}

			if answer := upload(t, e.client(t, tc.proto), e.base()+"/v1/items", body); answer != tc.early+"end" {
				t.Errorf("the client got %d bytes, want the whole answer", len(answer))
			}

			if n := <-got; n != size {
				t.Errorf("the host got %d bytes, want %d", n, size)
			}
		})
	}
}

// upload sends body and returns the answer.
func upload(t *testing.T, client *http.Client, url string, body io.Reader) string {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, body)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	got, err := io.ReadAll(resp.Body)
	if err = errors.Join(err, resp.Body.Close()); err != nil {
		t.Errorf("read the answer: %v", err)
	}

	return string(got)
}

// TestClientClosesAfterTheAnswer checks that the record of a complete answer has no
// failure when the client closes at once. The order of the two ends is random, so
// the test repeats.
//
// Guard under test: the end of an answer in relay, which reads only the watch.
func TestClientClosesAfterTheAnswer(t *testing.T) {
	t.Parallel()

	const (
		repeats = 200
		size    = 4096
	)

	// A rule with no credential has no scan, which would hold back the last bytes.
	e := newEnv(t, withRules(func(port int) string {
		return strings.Replace(defaultRules(port), `,"credential":"tok"`, "", 1)
	}), withHandler(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "4096")
		write(w, strings.Repeat("x", size))
	}))

	for range repeats {
		readAndClose(t, e, size)
	}

	if !poll(t, func() bool { return len(e.sink.requestRecords()) == repeats }) {
		t.Fatalf("the sink holds %d records of requests, want %d", len(e.sink.requestRecords()), repeats)
	}

	for _, rec := range e.sink.requestRecords() {
		if rec.Reason != proxy.ReasonNone {
			t.Fatalf("record = %+v, want no reason for a complete answer", rec)
		}
	}
}

// TestClientClosesBeforeTheEnd checks the record of a complete answer when the client
// closes and the host did not end the answer yet. The host waits for that close, so the
// order of the two ends is fixed.
//
// Guard under test: the use of answer in exchange.
func TestClientClosesBeforeTheEnd(t *testing.T) {
	t.Parallel()

	for _, size := range []int{0, 4096} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			t.Parallel()

			e := newEnv(t, withRules(func(port int) string {
				return strings.Replace(defaultRules(port), `,"credential":"tok"`, "", 1)
			}), withHandler(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", strconv.Itoa(size))
				write(w, strings.Repeat("x", size))
				flush(w)
				<-r.Context().Done()
			}))

			readAndClose(t, e, int64(size))

			if !poll(t, func() bool { return len(e.sink.requestRecords()) == 1 }) {
				t.Fatal("the sink holds no record of the request")
			}

			if rec := e.sink.requestRecords()[0]; rec.Reason != proxy.ReasonNone {
				t.Errorf("record = %+v, want no reason for a complete answer", rec)
			}
		})
	}
}

// TestClientClosesBeforeTheScanEnds checks that an answer with a scan for a credential
// is not complete when the client closes before the host ends it. The scan holds back the
// last bytes until that end, so the client does not have them.
//
// Guard under test: the check for a scan in exchange.
func TestClientClosesBeforeTheScanEnds(t *testing.T) {
	t.Parallel()

	const (
		repeats = 20
		size    = 99
	)

	e := newEnv(t, withHandler(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(size))
		write(w, strings.Repeat("x", size))
		flush(w)
		<-r.Context().Done()
	}))

	for range repeats {
		readAndClose(t, e, 1)
	}

	if !poll(t, func() bool { return len(e.sink.requestRecords()) == repeats }) {
		t.Fatalf("the sink holds %d records of requests, want %d", len(e.sink.requestRecords()), repeats)
	}

	for _, rec := range e.sink.requestRecords() {
		if rec.Reason != proxy.ReasonUpstreamFailed {
			t.Fatalf("record = %+v, want %q for an answer that the client did not get", rec, proxy.ReasonUpstreamFailed)
		}
	}
}

// TestUploadAfterASizedAnswer checks that the host still gets the whole upload after it
// sent all bytes of an answer whose size is known.
//
// Guard under test: answerReader.Read waits for the end of the host.
func TestUploadAfterASizedAnswer(t *testing.T) {
	t.Parallel()

	const size = 1 << 20

	got := make(chan int64, 1)
	e := newPipeEnv(t, withHandler(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "3")
		write(w, "end")
		flush(w)

		n, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			n = -1
		}

		got <- n
	}))

	body := unsized{strings.NewReader(strings.Repeat("u", size))}
	if answer := upload(t, e.client(t, http2), e.base()+"/v1/items", body); answer != "end" {
		t.Errorf("the client got %q, want the whole answer", answer)
	}

	if n := <-got; n != size {
		t.Errorf("the host got %d bytes, want %d", n, size)
	}
}

// TestAnswerThatWaitsForItsUpload checks that the write limit of one part of an answer
// ends with that part. The host sends the first part, reads an upload for much longer
// than the limit, and then ends its answer. The client uses HTTP/2, where a write
// limit that passes resets the stream, also when no write waits.
//
// Guard under test: the reset of the write deadline in emitter.write.
func TestAnswerThatWaitsForItsUpload(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		got := make(chan int64, 1)
		e := newPipeEnv(t, withLimits(slowLimits()), withHandler(earlyAnswer(strings.Repeat("x", slowPart), got)))

		client := e.client(t, http2)
		client.Timeout = 0

		answer := upload(t, client, e.base()+"/v1/items", unsized{&slowReader{t: t, left: slowParts}})
		if len(answer) != slowPart+len("end") {
			t.Errorf("the client got %d bytes, want %d", len(answer), slowPart+len("end"))
		}

		if n := <-got; n != slowParts {
			t.Errorf("the host got %d bytes, want %d", n, slowParts)
		}
	})
}

// slowReader gives one byte after each pause.
type slowReader struct {
	t    *testing.T
	left int
}

func (r *slowReader) Read(b []byte) (int, error) {
	if r.left == 0 {
		return 0, io.EOF
	}

	r.left--

	pause(r.t, slowPause)

	b[0] = 'u'

	return 1, nil
}

// readAndClose reads size bytes of an answer and closes the connection at once.
func readAndClose(t *testing.T, e *env, size int64) {
	t.Helper()

	c := dialTLSOver(t, e, e.dialProxy(t), e.caPool())

	send(t, c, "GET /v1/items HTTP/1.1\r\nHost: "+testHost+":"+portOf(e)+"\r\n\r\n")

	resp, err := http.ReadResponse(newReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}

	n, err := io.CopyN(io.Discard, resp.Body, size)
	if err = errors.Join(err, c.NetConn().Close()); err != nil || n != size {
		t.Errorf("the client got %d bytes, %v; want %d", n, err, size)
	}

	if err = resp.Body.Close(); err != nil {
		t.Logf("close the body: %v", err)
	}
}
