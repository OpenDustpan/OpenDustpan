package changeorders_test

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/changeorders"
)

const (
	typeLine   = "Content-Type: application/octet-stream\r\n"
	bodyCanary = "private-body-canary"
)

func uploadRequest(t *testing.T, message string) *http.Request {
	t.Helper()
	wire := "POST / HTTP/1.1\r\nHost: unit-canary.test\r\nConnection: close\r\n" + message
	r, err := http.ReadRequest(bufio.NewReader(strings.NewReader(wire)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := r.Body.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})

	return r.WithContext(t.Context())
}

func TestUploadPartsMedia(t *testing.T) {
	t.Parallel()
	length := fmt.Sprintf("Content-Length: %d\r\n", len(bodyCanary))
	for name, headers := range map[string]string{
		"missing":          "",
		"empty":            "Content-Type:\r\n",
		"wrong":            "Content-Type: application/json\r\n",
		"same length":      "Content-Type: application/octet-strean\r\n",
		"duplicate":        typeLine + typeLine,
		"conflict":         typeLine + "content-type: text/canary\r\n",
		"reverse conflict": "Content-Type: text/canary\r\n" + typeLine,
		"joined":           "Content-Type: application/octet-stream, text/canary\r\n",
		"malformed":        "Content-Type: application /octet-stream\r\n",
		"parameter":        "Content-Type: application/octet-stream; charset=utf-8\r\n",
		"empty parameter":  "Content-Type: application/octet-stream;\r\n",
		"broken quote":     "Content-Type: application/octet-stream; x=\"canary\r\n",
		"unicode fold":     "Content-Type: application/octet-\u017ftream\r\n",
		"encoded":          typeLine + "Content-Encoding: gzip\r\n",
		"identity":         typeLine + "Content-Encoding: identity\r\n",
		"empty encoding":   typeLine + "Content-Encoding:\r\n",
		"two encodings":    typeLine + "Content-Encoding:\r\ncontent-encoding: canary\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := uploadRequest(t, headers+length+"\r\n"+bodyCanary)
			checkMediaRefusal(t, r)
		})
	}
}

type forbiddenBody struct{ t *testing.T }

func (b *forbiddenBody) Read([]byte) (int, error) {
	b.t.Fatal("read the request body")
	return 0, io.EOF
}

func (b *forbiddenBody) Close() error {
	b.t.Fatal("closed the request body")
	return nil
}

func validateWithoutBody(t *testing.T, r *http.Request) error {
	t.Helper()
	probe := &forbiddenBody{t: t}
	r.Body = probe
	err := changeorders.ValidateUploadMedia(r)
	if r.Body != probe {
		t.Fatal("replaced the request body")
	}
	return err
}

func checkMediaRefusal(t *testing.T, r *http.Request) {
	t.Helper()
	err := validateWithoutBody(t, r)
	const want = "send application/octet-stream without encoding"
	if _, ok := errors.AsType[changeorders.UploadMediaError](err); !ok {
		t.Fatal("expected a typed media refusal")
	}
	if err == nil || !errors.Is(err, changeorders.ErrUploadMedia) || err.Error() != want || errors.Unwrap(err) != nil {
		t.Fatal("expected only the upload media error")
	}
}

func TestUploadPartsEncodedChunked(t *testing.T) {
	t.Parallel()
	headers := typeLine + "Content-Encoding: gzip\r\nTransfer-Encoding: chunked\r\n\r\n"
	checkMediaRefusal(t, uploadRequest(t, headers+chunkedUpload(bodyCanary)))
}

func chunkedUpload(body string) string {
	return fmt.Sprintf("%x\r\n%s\r\n0\r\n\r\n", len(body), body)
}

func TestUploadPartsTransfer(t *testing.T) {
	t.Parallel()
	for name, wire := range map[string]string{
		"fixed":   fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(bodyCanary), bodyCanary),
		"chunked": "Transfer-Encoding: chunked\r\n\r\n" + chunkedUpload(bodyCanary),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := uploadRequest(t, "content-type: \tApplication/OCTET-Stream \t\r\n"+wire)
			if err := validateWithoutBody(t, r); err != nil {
				t.Fatal(err)
			}
		})
	}
}
