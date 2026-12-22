package uploadframe_test

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/uploadframe"
)

// TestUploadPartsTransport sends raw requests to a real HTTP server. A sender that
// ends too early must not look like an outage of the server.
func TestUploadPartsTransport(t *testing.T) {
	t.Parallel()
	b := string(frame("display", "saved"))
	known := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(b))
	const chunked = "Transfer-Encoding: chunked\r\n\r\n"
	chunk := func(s string) string { return fmt.Sprintf("%x\r\n%s\r\n", len(s), s) }
	for name, tc := range map[string]struct {
		request string
		want    error
	}{
		"known":            {known + b, nil},
		"chunked":          {chunked + chunk(b[:50]) + chunk(b[50:]) + "0\r\n\r\n", nil},
		"known cut":        {known + b[:85], uploadframe.ErrInvalid},
		"chunked cut":      {chunked + chunk(b[:85]), uploadframe.ErrInvalid},
		"no last chunk":    {chunked + chunk(b), uploadframe.ErrInvalid},
		"short frame":      {chunked + chunk(b[:85]) + "0\r\n\r\n", uploadframe.ErrInvalid},
		"no chunk length":  {chunked + "canary\r\n", uploadframe.ErrRead},
		"extra last chunk": {chunked + chunk(b) + chunk("x") + "0\r\n\r\n", uploadframe.ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := upload(t, tc.request); !errors.Is(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// upload sends request, closes the sending side and returns the error of Read.
func upload(t *testing.T, request string) error {
	t.Helper()
	result := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		result <- uploadframe.Read(r.Body, r.ContentLength, io.Discard, io.Discard)
	}))
	defer srv.Close()
	var dialer net.Dialer
	conn, err := dialer.DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}()
	if _, err = io.WriteString(conn, "POST / HTTP/1.1\r\nHost: upload.test\r\n"+request); err != nil {
		t.Fatal(err)
	}
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		t.Fatal("no TCP connection")
	}
	if err = tcp.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-result:
		return got
	case <-time.After(30 * time.Second):
		t.Fatal("the server did not finish the read")
		return nil
	}
}
