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
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
	"time"
	"weak"

	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/stack"
)

// byteCount counts the bytes that it gets.
type byteCount int64

func (c *byteCount) Write(p []byte) (int, error) {
	*c += byteCount(len(p))

	return len(p), nil
}

// atEnd is an empty body that runs a function when the handler reads it.
type atEnd func()

func (f atEnd) Read([]byte) (int, error) {
	f()

	return 0, io.EOF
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

func bodyRequest(t *testing.T, body io.Reader) *http.Request {
	t.Helper()

	return httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", body)
}

// valuesRoute is a route that reads a batch and gives it to use.
func valuesRoute(use func(http.ResponseWriter, [][]byte)) bodyRoute[[][]byte] {
	return bodyRoute[[][]byte]{
		owner:    "a",
		limit:    batchBodyLimit,
		tooLarge: secret.ErrTooLarge,
		decode:   decodeBatch("values"),
		use:      use,
		start:    nil,
	}
}

func noValues(t *testing.T) func(http.ResponseWriter, [][]byte) {
	t.Helper()

	return func(http.ResponseWriter, [][]byte) { t.Error("the route got the values of a refused body") }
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

// TestServeBodyBatch sends bodies straight to the reader of a batch.
func TestServeBodyBatch(t *testing.T) {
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
			name: "deep field that is skipped", gzip: false, gate: big, want: http.StatusOK, n: 1,
			body: `{"x":[[{"a":[1,"b",null]}]],"values":["YQ=="]}`,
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

	r := bodyRequest(t, strings.NewReader(b.body))
	if b.gzip {
		r = bodyRequest(t, bytes.NewReader(gzipped(t, b.body)))
		r.Header.Set("Content-Encoding", "gzip")
	}

	got := -1

	serveBody(h, w, r, valuesRoute(func(_ http.ResponseWriter, values [][]byte) {
		got = len(values)

		// The work on the values is under the reservation too.
		if held, least := h.gate.InFlight(), int64(b.n*listValueCost); held < least {
			t.Errorf("reserved %d bytes for %d values, want at least %d", held, b.n, least)
		}
	}))

	want := b.n
	if b.want != http.StatusOK {
		want = -1
	}

	if got != want || w.Code != b.want {
		t.Errorf("%d values, status %d, want %d and %d: %s", got, w.Code, want, b.want, w.Body)
	}

	if held := h.gate.InFlight(); held != 0 {
		t.Errorf("%d bytes stay reserved after the request", held)
	}
}

// TestServeBodyRefusalText checks that each limit has the error of the domain and
// names the number.
func TestServeBodyRefusalText(t *testing.T) {
	t.Parallel()

	for body, want := range map[string]string{
		emptyValues(secret.MaxBatchValues + 1): "secret too large: the list has too many values: the limit is 100000",
		emptyValues(50_000): "secret too large: the request needs more memory than " +
			"--max-body-bytes-in-flight allows: 4194304 bytes",
	} {
		gate := int64(4 << 20)
		if len(body) > 1<<18 {
			gate = 64 << 20
		}

		h, w := listHandler(t, gate), httptest.NewRecorder()
		serveBody(h, w, bodyRequest(t, strings.NewReader(body)), valuesRoute(noValues(t)))

		var answer struct {
			Message string `json:"message"`
			Code    string `json:"errorCode"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}

		if answer.Message != want || answer.Code != "secret.too-large" {
			t.Errorf("answer = %+v, want %q", answer, want)
		}
	}
}

// TestServeBodyThatIsNoGzip checks that a body with a wrong encoding frees its
// reservation and gets one answer.
func TestServeBodyThatIsNoGzip(t *testing.T) {
	t.Parallel()

	h, w := listHandler(t, 64<<20), httptest.NewRecorder()
	r := bodyRequest(t, strings.NewReader(`{"values":[]}`))
	r.Header.Set("Content-Encoding", "gzip")

	serveBody(h, w, r, valuesRoute(noValues(t)))

	if held := h.gate.InFlight(); w.Code != http.StatusBadRequest || held != 0 {
		t.Errorf("status %d, %d bytes reserved, want 400 and 0", w.Code, held)
	}

	if n := strings.Count(w.Body.String(), `"code"`); n != 1 {
		t.Errorf("%d answers, want 1: %s", n, w.Body)
	}
}

// TestServeBodyThatPanics checks that a panic in the route frees the reservation.
func TestServeBodyThatPanics(t *testing.T) {
	t.Parallel()

	h := listHandler(t, 64<<20)

	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic is lost")
			}
		}()

		serveBody(h, httptest.NewRecorder(), bodyRequest(t, strings.NewReader(`{"values":[]}`)),
			valuesRoute(func(_ http.ResponseWriter, _ [][]byte) { panic("route") }))
	}()

	if held := h.gate.InFlight(); held != 0 {
		t.Errorf("%d bytes stay reserved after the panic", held)
	}
}

// TestDecodeBatchOrNull checks that null is an empty batch, and that a body with no
// list is still wrong.
func TestDecodeBatchOrNull(t *testing.T) {
	t.Parallel()

	for body, want := range map[string]int{`{"values":null}`: http.StatusOK, `{}`: http.StatusBadRequest} {
		h, w := listHandler(t, 0), httptest.NewRecorder()

		route := valuesRoute(func(_ http.ResponseWriter, values [][]byte) {
			if values == nil || len(values) != 0 {
				t.Errorf("%s: values = %v, want an empty list", body, values)
			}
		})
		route.decode = decodeBatchOrNull("values")
		serveBody(h, w, bodyRequest(t, strings.NewReader(body)), route)

		if w.Code != want {
			t.Errorf("%s: status = %d, want %d", body, w.Code, want)
		}
	}
}

// reserve gives another person n bytes of g.
func reserve(t *testing.T, g *bodygate.Gate, n int64) *bodygate.Lease {
	t.Helper()

	lease, err := g.Open(httptest.NewRecorder(), bodyRequest(t, strings.NewReader("")), "another person", n)
	if err != nil {
		t.Fatalf("reserve %d bytes: %v", n, err)
	}

	if err := lease.Charge(n); err != nil {
		t.Fatalf("reserve %d bytes: %v", n, err)
	}

	return lease
}

func testDecoder(t *testing.T, body io.Reader) *bodyDecoder {
	t.Helper()

	lease := reserve(t, bodygate.New(64<<20), 1)

	return &bodyDecoder{
		json: json.NewDecoder(
			body,
		),
		raw:    body,
		budget: &bodyBudget{lease: lease, spent: 0, tooLarge: secret.ErrTooLarge},
	}
}

// TestReadListStopsAtTheLimit checks that the decode does not go to the end of a
// list before it refuses it.
func TestReadListStopsAtTheLimit(t *testing.T) {
	t.Parallel()

	const limit = 1000

	var read byteCount

	list := "[" + strings.TrimSuffix(strings.Repeat(`"",`, 400*limit), ",") + "]"

	_, err := readList[string](testDecoder(t, io.TeeReader(strings.NewReader(list), &read)), limit)
	if !errors.Is(err, errListTooLong) {
		t.Fatalf("readList = %v, want errListTooLong", err)
	}

	if most := byteCount(20 * limit); read > most {
		t.Errorf("read %d bytes of the body, want at most %d", read, most)
	}
}

// TestSkipLimitsTheLevels checks that a field that the server skips cannot have any
// number of levels: the decoder keeps some bytes for each open list.
func TestSkipLimitsTheLevels(t *testing.T) {
	t.Parallel()

	for depth, right := range map[int]bool{1000: true, 1_000_000: false} {
		value := strings.Repeat("[", depth) + strings.Repeat("]", depth)
		if err := testDecoder(t, strings.NewReader(value)).skip(); (err == nil) != right {
			t.Errorf("%d levels: skip = %v, want no error: %t", depth, err, right)
		}
	}
}

// TestRefusedListReachesTheClient sends a list that is much larger than the
// buffers of the connection. The client must get the answer, not a reset.
func TestRefusedListReachesTheClient(t *testing.T) {
	t.Parallel()

	h := listHandler(t, 64<<20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := valuesRoute(noValues(t))
		route.limit = 32 << 20
		serveBody(h, w, r, route)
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

// TestRefusedBodyKeepsNoValue sends a right list and then a second value. While the
// server waits for the rest of the body, the list must be out of its memory and the
// budget must be free, else a slow client holds memory that nothing counts.
func TestRefusedBodyKeepsNoValue(t *testing.T) {
	t.Parallel()

	h, w := listHandler(t, 64<<20), httptest.NewRecorder()

	var kept weak.Pointer[[1 << 20]byte]

	held, alive := int64(-1), true
	rest := atEnd(func() {
		runtime.GC()

		held, alive = h.gate.InFlight(), kept.Value() != nil
	})

	serveBody(h, w, bodyRequest(t, io.MultiReader(strings.NewReader(`{"values":[]}{}`), rest)),
		bodyRoute[*[1 << 20]byte]{
			owner:    "a",
			limit:    batchBodyLimit,
			tooLarge: secret.ErrTooLarge,
			decode: func(d *bodyDecoder) (*[1 << 20]byte, error) {
				value := new([1 << 20]byte)
				kept = weak.Make(value)

				_, err := decodeBatch("values")(d)

				return value, err
			},
			use:   func(http.ResponseWriter, *[1 << 20]byte) { t.Error("the route got the value of a refused body") },
			start: nil,
		})

	if w.Code != http.StatusBadRequest || held != 0 || alive {
		t.Errorf("status %d, %d bytes reserved, value in memory = %t, want 400, 0 and false", w.Code, held, alive)
	}
}

// deadlineWriter records the first deadline of the read.
type deadlineWriter struct {
	*httptest.ResponseRecorder

	err      error
	deadline time.Time
}

func (d *deadlineWriter) SetReadDeadline(at time.Time) error {
	if d.deadline.IsZero() {
		d.deadline = at
	}

	return d.err
}

// TestRefusedBodyHasLimits checks the limits in bytes and in time of the rest of a
// refused body.
func TestRefusedBodyHasLimits(t *testing.T) {
	t.Parallel()

	const limit = 1 << 20

	for name, row := range map[string]struct {
		err  error
		most byteCount
	}{
		"deadline":                   {nil, limit},
		"writer with no deadline":    {http.ErrNotSupported, limit},
		"deadline that does not set": {net.ErrClosed, 0},
	} {
		w := &deadlineWriter{ResponseRecorder: httptest.NewRecorder(), err: row.err, deadline: time.Time{}}

		var read byteCount

		body := io.TeeReader(strings.NewReader(strings.Repeat("x", 3*limit)), &read)
		h, r := listHandler(t, 0), bodyRequest(t, body)

		lease, err := h.gate.Open(w, r, "a", 1)
		if err != nil {
			t.Fatal(err)
		}

		h.refuseBody(w, r, lease, limit, errInvalidBody)

		if left := time.Until(w.deadline); left <= 0 || left > bodygate.StallTime {
			t.Errorf("%s: the read ends in %s, want at most %s", name, left, bodygate.StallTime)
		}

		if read != row.most || w.Code != http.StatusBadRequest {
			t.Errorf("%s: read %d bytes, status %d, want %d and 400", name, read, w.Code, row.most)
		}
	}
}

// TestTooLongBodyIsNotRead checks that the server reads no more of a body that is
// over its limit.
func TestTooLongBodyIsNotRead(t *testing.T) {
	t.Parallel()

	var read byteCount

	w := httptest.NewRecorder()
	body := io.TeeReader(strings.NewReader("rest"), &read)
	h, r := listHandler(t, 0), bodyRequest(t, body)

	lease, err := h.gate.Open(w, r, "a", 1)
	if err != nil {
		t.Fatal(err)
	}

	h.refuseBody(w, r, lease, batchBodyLimit, errBodyTooLong)

	if read != 0 || w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("read %d bytes, status %d, want 0 and 413", read, w.Code)
	}
}

// TestServeBodyBusy checks that a body that fits, but not now, gets 503 with
// Retry-After, both before and during the read.
func TestServeBodyBusy(t *testing.T) {
	t.Parallel()

	for name, free := range map[string]int64{"before the read": 10, "during the read": 1 << 20} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			const gate = 64 << 20

			h, w := listHandler(t, gate), httptest.NewRecorder()
			reserve(t, h.gate, gate-free)

			serveBody(h, w, bodyRequest(t, strings.NewReader(emptyValues(20_000))), valuesRoute(noValues(t)))

			if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
				t.Fatalf("status %d, Retry-After %q", w.Code, w.Header().Get("Retry-After"))
			}

			if held := h.gate.InFlight(); held != gate-free {
				t.Errorf("reserved %d bytes after the request, want %d", held, gate-free)
			}
		})
	}
}

// TestDecodeEvents checks the bodies of events that the CLI can send, and the limit
// of the events of one call.
func TestDecodeEvents(t *testing.T) {
	t.Parallel()

	many := func(n int) string {
		return `{"events":[` + strings.TrimSuffix(strings.Repeat(`{"sequence":2},`, n), ",") + `]}`
	}

	for name, row := range map[string]struct {
		body string
		n    int
		want error
	}{
		"two events":      {`{"events":[{"sequence":1,"timestamp":2},{"sequence":2,"timestamp":2}]}`, 2, nil},
		"empty list":      {`{"events":[]}`, 0, nil},
		"null":            {`{"events":null}`, 0, nil},
		"no field":        {`{}`, 0, nil},
		"event of a text": {`{"events":["x"]}`, 0, errInvalidBody},
		"limit":           {many(maxEventsPerBatch), maxEventsPerBatch, nil},
		"above the limit": {many(maxEventsPerBatch + 1), 0, errListTooLong},
	} {
		events, err := decodeEvents(testDecoder(t, strings.NewReader(row.body)))
		if !errors.Is(err, row.want) || len(events) != row.n {
			t.Errorf("%s: %d events, %v, want %d, %v", name, len(events), err, row.n, row.want)

			continue
		}

		if row.n > 0 && (events[1].Sequence != 2 || !json.Valid(events[1].Payload)) {
			t.Errorf("%s: event = %+v", name, events[1])
		}
	}
}

// TestRouteOfEvents checks the error of the domain of an event batch.
func TestRouteOfEvents(t *testing.T) {
	t.Parallel()

	h, w := listHandler(t, 0), httptest.NewRecorder()
	body := `{"events":[` + strings.Repeat(`{},`, maxEventsPerBatch) + `{}]}`

	var call LeaseCall

	h.recordEvents(w, bodyRequest(t, strings.NewReader(body)), call)

	if w.Code != http.StatusRequestEntityTooLarge || !strings.Contains(w.Body.String(), stack.ErrTooLarge.Error()) {
		t.Errorf("answer = %d %s, want 413 with the error of a stack", w.Code, w.Body)
	}
}

// TestWrappedEndIsNoEndOfTheValue proves that a body with a complete value is refused
// when its last read fails with an error that wraps io.EOF.
func TestWrappedEndIsNoEndOfTheValue(t *testing.T) {
	t.Parallel()

	h := listHandler(t, 64<<20)
	rec := httptest.NewRecorder()
	serveBody(h, rec, bodyRequest(t, io.MultiReader(strings.NewReader(`{"values":["YQ=="]}`),
		iotest.ErrReader(fmt.Errorf("the connection ended: %w", io.EOF)))), valuesRoute(noValues(t)))

	if rec.Code < http.StatusBadRequest {
		t.Errorf("answer = %d %s, want a refusal", rec.Code, rec.Body)
	}
}
