package uploadframe_test

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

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
			if got := upload(t, tc.request).err; !errors.Is(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUploadPartsWithoutContentLength(t *testing.T) {
	t.Parallel()
	const chunked = "Transfer-Encoding: chunked\r\n\r\n"
	const end = "0\r\n\r\n"
	t.Run("empty chunked", func(t *testing.T) {
		t.Parallel()
		checkEmptyUpload(t, upload(t, chunked+end), -1)
	})
	t.Run("no length or transfer coding", func(t *testing.T) {
		t.Parallel()
		checkEmptyUpload(t, upload(t, "\r\n"), 0)
	})
	t.Run("whole chunked frame", func(t *testing.T) {
		t.Parallel()
		b := frame("display", "saved")
		got := upload(t, chunked+fmt.Sprintf("%x\r\n%s\r\n", len(b), b)+end)
		if got.length != -1 || got.err != nil {
			t.Fatalf("length %d, error %v, want unknown length and success", got.length, got.err)
		}
		if got.display.data != "display" || got.saved.data != "saved" {
			t.Fatal("wrong bytes staged for the chunked frame")
		}
	})
}

func checkEmptyUpload(t *testing.T, got uploadResult, length int64) {
	t.Helper()
	if got.length != length {
		t.Fatalf("parsed length %d, want %d", got.length, length)
	}
	if !errors.Is(got.err, uploadframe.ErrInvalid) || got.err.Error() != uploadframe.ErrInvalid.Error() {
		t.Fatalf("got %v, want %v", got.err, uploadframe.ErrInvalid)
	}
	if got.display.calls != 0 || got.saved.calls != 0 {
		t.Fatal("empty upload reached a staging writer")
	}
}

type stage struct {
	calls int
	data  string
}

func (s *stage) Write(p []byte) (int, error) {
	s.calls++
	s.data += string(p)
	return len(p), nil
}

type uploadResult struct {
	length         int64
	display, saved stage
	err            error
}

// upload sends a raw POST and closes the sending side.
func upload(t *testing.T, request string) uploadResult {
	t.Helper()
	result := make(chan uploadResult, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var got uploadResult
		got.length = r.ContentLength
		got.err = uploadframe.Read(r.Body, got.length, &got.display, &got.saved)
		result <- got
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
	return <-result
}
