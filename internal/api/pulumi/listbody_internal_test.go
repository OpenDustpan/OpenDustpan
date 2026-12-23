package pulumi

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/pkg/secret"
)

// countedBody counts the bytes that a handler reads.
type countedBody struct {
	r io.Reader
	n int64
}

func (c *countedBody) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)

	return n, err //nolint:wrapcheck // The reader under test must see io.EOF unchanged.
}

func listHandler(t *testing.T, gate int64) *Handler {
	t.Helper()

	h := new(Handler)
	h.gate = bodygate.New(gate)
	h.logger = slog.New(slog.DiscardHandler)

	return h
}

func emptyValues(n int) string {
	return `{"values":[` + strings.TrimSuffix(strings.Repeat(`"",`, n), ",") + `]}`
}

func gzipped(t *testing.T, text string) []byte {
	t.Helper()

	var out bytes.Buffer

	w := gzip.NewWriter(&out)
	if _, err := io.WriteString(w, text); err != nil {
		t.Fatalf("compress: %v", err)
	}

	if err := w.Close(); err != nil {
		t.Fatalf("compress: %v", err)
	}

	return out.Bytes()
}

// batchBody is one body for the reader of a batch.
type batchBody struct {
	name string
	body string
	gzip bool
	// gate is the size of the memory budget.
	gate int64
	want int
	// n is the number of values that the reader gives.
	n int
}

// batchBodyLimit is the most bytes of a body in the tests.
const batchBodyLimit = 8 << 20

// TestDecodeBodyBatch sends bodies straight to the reader of a batch.
func TestDecodeBodyBatch(t *testing.T) {
	t.Parallel()

	const (
		limit = batchBodyLimit
		big   = 64 << 20
	)

	for _, tt := range []batchBody{
		{
			name: "two values", gzip: false, gate: big, want: http.StatusOK, n: 2,
			body: `{"values":["YQ==",""]}`,
		},
		{
			name: "another field is skipped", gzip: false, gate: big, want: http.StatusOK, n: 1,
			body: `{"x":{"y":[1]},"values":["YQ=="]}`,
		},
		{
			name: "empty list", gzip: false, gate: big, want: http.StatusOK, n: 0,
			body: `{"values":[]}`,
		},
		{
			name: "limit of the count", gzip: false, gate: big, want: http.StatusOK, n: secret.MaxBatchValues,
			body: emptyValues(secret.MaxBatchValues),
		},
		{
			name: "one value above the count", gzip: false, gate: big, want: http.StatusRequestEntityTooLarge, n: 0,
			body: emptyValues(secret.MaxBatchValues + 1),
		},
		{
			name: "small body that needs more memory than is free", gzip: false, gate: 4 << 20, want: http.StatusRequestEntityTooLarge, n: 0,
			body: emptyValues(50_000),
		},
		{
			name: "compressed body above the budget", gzip: true, gate: 2 << 20, want: http.StatusRequestEntityTooLarge, n: 0,
			body: `{"values":["` + strings.Repeat("AAAA", 1<<20) + `"]}`,
		},
		{
			name: "body above its limit", gzip: true, gate: big, want: http.StatusRequestEntityTooLarge, n: 0,
			body: `{"values":["` + strings.Repeat("AAAA", 3<<20) + `"]}`,
		},
		{
			name: "spaces after the value above the limit", gzip: true, gate: big, want: http.StatusRequestEntityTooLarge, n: 0,
			body: `{"values":[]}` + strings.Repeat(" ", limit+1-len(`{"values":[]}`)),
		},
		{
			name: "plain body above its limit", gzip: false, gate: big, want: http.StatusRequestEntityTooLarge, n: 0,
			body: `{"values":["` + strings.Repeat("AAAA", 3<<20) + `"]}`,
		},
		{
			name: "null", gzip: false, gate: big, want: http.StatusBadRequest, n: 0,
			body: `{"values":null}`,
		},
		{
			name: "field that is missing", gzip: false, gate: big, want: http.StatusBadRequest, n: 0,
			body: `{}`,
		},
		{
			name: "field twice", gzip: false, gate: big, want: http.StatusBadRequest, n: 0,
			body: `{"values":["YQ=="],"values":[]}`,
		},
		{
			name: "no object", gzip: false, gate: big, want: http.StatusBadRequest, n: 0,
			body: `["YQ=="]`,
		},
		{
			name: "no list", gzip: false, gate: big, want: http.StatusBadRequest, n: 0,
			body: `{"values":{"a":1}}`,
		},
		{
			name: "no base64", gzip: false, gate: big, want: http.StatusBadRequest, n: 0,
			body: `{"values":["%"]}`,
		},
		{
			name: "cut body", gzip: false, gate: big, want: http.StatusBadRequest, n: 0,
			body: `{"values":["YQ==",`,
		},
		{
			name: "list that does not end", gzip: false, gate: big, want: http.StatusBadRequest, n: 0,
			body: `{"values":["YQ=="`,
		},
		{
			name: "second document", gzip: false, gate: big, want: http.StatusBadRequest, n: 0,
			body: `{"values":[]}{}`,
		},
		{
			name: "empty body", gzip: false, gate: big, want: http.StatusBadRequest, n: 0,
			body: ``,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tt.check(t)
		})
	}
}

func (b *batchBody) check(t *testing.T) {
	t.Helper()

	h, w := listHandler(t, b.gate), httptest.NewRecorder()

	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(b.body))
	if b.gzip {
		r = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", bytes.NewReader(gzipped(t, b.body)))
		r.Header.Set("Content-Encoding", "gzip")
	}

	var values [][]byte

	release, ok := h.decodeBody(w, r, batchBodyLimit, func(d *bodyDecoder) error {
		var err error

		values, err = decodeBatch("values")(d)

		return err
	})

	if ok != (b.want == http.StatusOK) || w.Code != b.want {
		t.Fatalf("ok = %v, status %d, want %d: %s", ok, w.Code, b.want, w.Body)
	}

	if ok {
		if len(values) != b.n {
			t.Errorf("values = %d, want %d", len(values), b.n)
		}

		if held, least := h.gate.InFlight(), int64(b.n*listValueCost); held < least {
			t.Errorf("reserved %d bytes for %d values, want at least %d", held, b.n, least)
		}

		release()
	}

	if held := h.gate.InFlight(); held != 0 {
		t.Errorf("%d bytes stay reserved after the request", held)
	}
}

// TestDecodeBodyThatIsNoGzip checks that a body with a wrong encoding frees its
// reservation.
func TestDecodeBodyThatIsNoGzip(t *testing.T) {
	t.Parallel()

	h, w := listHandler(t, 64<<20), httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(`{"values":[]}`))
	r.Header.Set("Content-Encoding", "gzip")

	_, ok := h.decodeBody(w, r, 8<<20, func(*bodyDecoder) error { return nil })
	if held := h.gate.InFlight(); ok || w.Code != http.StatusBadRequest || held != 0 {
		t.Errorf("ok = %v, status %d, %d bytes reserved, want 400 and 0", ok, w.Code, held)
	}
}

// TestDecodeBatchOrNull checks that null is an empty batch, and that a body with no
// list is still wrong.
func TestDecodeBatchOrNull(t *testing.T) {
	t.Parallel()

	for body, want := range map[string]int{`{"values":null}`: http.StatusOK, `{}`: http.StatusBadRequest} {
		h, w := listHandler(t, 0), httptest.NewRecorder()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(body))

		release, ok := h.decodeBody(w, r, 8<<20, func(d *bodyDecoder) error {
			values, err := decodeBatchOrNull("values")(d)
			if err == nil && (values == nil || len(values) != 0) {
				t.Errorf("%s: values = %v, want an empty list", body, values)
			}

			return err
		})
		if ok {
			release()
		}

		if w.Code != want {
			t.Errorf("%s: status = %d, want %d", body, w.Code, want)
		}
	}
}

// TestReadListStopsAtTheLimit checks that the decode does not go to the end of a
// list before it refuses it.
func TestReadListStopsAtTheLimit(t *testing.T) {
	t.Parallel()

	const limit = 1000

	lease, ok := bodygate.NewLease(bodygate.New(64<<20), 1)
	if !ok {
		t.Fatal("the gate is not free")
	}

	budget := &bodyBudget{lease: lease, spent: 0}
	body := &countedBody{
		r: strings.NewReader(strings.TrimSuffix("["+strings.Repeat(`"",`, 400*limit), ",") + "]"),
		n: 0,
	}

	_, err := readList[string](&bodyDecoder{json: json.NewDecoder(body), budget: budget}, limit)
	if !errors.Is(err, errListTooLong) {
		t.Fatalf("readList = %v, want errListTooLong", err)
	}

	if most := int64(20 * limit); body.n > most {
		t.Errorf("read %d bytes of the body, want at most %d", body.n, most)
	}
}

// TestRefusedListReachesTheClient sends a list that is much larger than the
// buffers of the connection. The client must get the answer, not a reset.
func TestRefusedListReachesTheClient(t *testing.T) {
	t.Parallel()

	h := listHandler(t, 64<<20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		release, ok := h.decodeBody(w, r, 32<<20, func(d *bodyDecoder) error {
			_, err := decodeBatch("values")(d)

			return err
		})
		if ok {
			release()
		}
	}))
	t.Cleanup(srv.Close)

	conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})

	// This client reads nothing before it sent the whole body.
	body := emptyValues(5_000_000)

	request := fmt.Sprintf("POST / HTTP/1.1\r\nHost: test\r\nContent-Length: %d\r\n\r\n%s", len(body), body)

	if _, err = io.WriteString(conn, request); err != nil {
		t.Fatalf("send the body: %v", err)
	}

	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("read the answer: %v", err)
	}

	if err = resp.Body.Close(); err != nil {
		t.Error(err)
	}

	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("status = %d, want 413", resp.StatusCode)
	}
}

// lastRead runs end when the handler reads the end of the body.
type lastRead struct {
	r   io.Reader
	end func()
}

func (l *lastRead) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	if errors.Is(err, io.EOF) {
		l.end()
	}

	return n, err //nolint:wrapcheck // The reader under test must see io.EOF unchanged.
}

// TestRefusedListHoldsNoBudget checks that a client that sends the rest of a refused
// body slowly keeps no part of the budget.
func TestRefusedListHoldsNoBudget(t *testing.T) {
	t.Parallel()

	h, w := listHandler(t, 64<<20), httptest.NewRecorder()
	held := int64(-1)
	body := &lastRead{r: strings.NewReader(emptyValues(1_000_000)), end: func() { held = h.gate.InFlight() }}

	_, ok := h.decodeBody(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", body), 8<<20,
		func(d *bodyDecoder) error {
			_, err := decodeBatch("values")(d)

			return err
		})
	if ok || held != 0 {
		t.Errorf("ok = %v, %d bytes reserved at the end of the body, want 0", ok, held)
	}
}

// TestReadEventsLimit checks the limit of the events of one call.
func TestReadEventsLimit(t *testing.T) {
	t.Parallel()

	for n, want := range map[int]int{maxEventsPerBatch: http.StatusOK, maxEventsPerBatch + 1: http.StatusRequestEntityTooLarge} {
		h, w := listHandler(t, 0), httptest.NewRecorder()
		body := `{"events":[` + strings.TrimSuffix(strings.Repeat(`{"sequence":1},`, n), ",") + `]}`

		events, ok := h.readEvents(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/",
			strings.NewReader(body)))
		if w.Code != want || ok != (want == http.StatusOK) || ok && len(events) != n {
			t.Errorf("%d events: ok = %v, %d read, status %d, want %d", n, ok, len(events), w.Code, want)
		}
	}
}

// TestDecodeBodyBusy checks that a body that fits, but not now, gets 503 with
// Retry-After, both before and during the read.
func TestDecodeBodyBusy(t *testing.T) {
	t.Parallel()

	for name, free := range map[string]int64{"before the read": 10, "during the read": 1 << 20} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			const gate = 64 << 20

			h, w := listHandler(t, gate), httptest.NewRecorder()
			if !h.gate.Acquire(gate - free) {
				t.Fatal("the gate is not free")
			}

			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/",
				strings.NewReader(emptyValues(20_000)))

			_, ok := h.decodeBody(w, r, 8<<20, func(d *bodyDecoder) error {
				_, err := decodeBatch("values")(d)

				return err
			})
			if ok || w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
				t.Fatalf("ok = %v, status %d, Retry-After %q", ok, w.Code, w.Header().Get("Retry-After"))
			}

			if held := h.gate.InFlight(); held != gate-free {
				t.Errorf("reserved %d bytes after the request, want %d", held, gate-free)
			}
		})
	}
}

// TestReadEventsAccepts checks the bodies of events that the CLI can send.
func TestReadEventsAccepts(t *testing.T) {
	t.Parallel()

	for body, want := range map[string]int{
		`{"events":[{"sequence":1,"timestamp":2},{"sequence":2,"timestamp":2}]}`: 2,
		`{"events":[]}`: 0, `{"events":null}`: 0, `{}`: 0,
	} {
		h, w := listHandler(t, 0), httptest.NewRecorder()

		events, ok := h.readEvents(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/",
			strings.NewReader(body)))
		if !ok || len(events) != want {
			t.Errorf("%s: ok = %v, %d events, want %d: %s", body, ok, len(events), want, w.Body)

			continue
		}

		if want != 0 && (events[1].Sequence != 2 || !json.Valid(events[1].Payload)) {
			t.Errorf("%s: event = %+v", body, events[1])
		}
	}
}
