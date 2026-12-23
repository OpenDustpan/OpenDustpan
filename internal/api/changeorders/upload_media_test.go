package changeorders_test

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"opendustpan.org/opendustpan/internal/api/changeorders"
	"opendustpan.org/opendustpan/internal/uploadframe"
)

const (
	typeLine    = "Content-Type: application/octet-stream\r\n"
	displayPart = " {\r\n} display-canary"
	savedPart   = "\x00\xffsaved-canary"
)

func uploadBody() string {
	b := binary.BigEndian.AppendUint64(nil, uint64(len(displayPart)))
	b = binary.BigEndian.AppendUint64(b, uint64(len(savedPart)))
	display := sha256.Sum256([]byte(displayPart))
	saved := sha256.Sum256([]byte(savedPart))
	b = append(b, display[:]...)
	b = append(b, saved[:]...)

	return string(b) + displayPart + savedPart
}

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
	body := uploadBody()
	length := fmt.Sprintf("Content-Length: %d\r\n", len(body))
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
			r := uploadRequest(t, headers+length+"\r\n"+body)
			assertUntouched(t, r, changeorders.ErrUploadMedia)
		})
	}
}

type forbiddenIO struct{ t *testing.T }

func (f forbiddenIO) Read([]byte) (int, error) {
	f.t.Fatal("read the body")
	return 0, io.EOF
}

func (f forbiddenIO) Write([]byte) (int, error) {
	f.t.Fatal("wrote to staging")
	return 0, io.ErrShortWrite
}

func assertUntouched(t *testing.T, r *http.Request, want error) {
	t.Helper()
	probe := forbiddenIO{t: t}
	r.Body = io.NopCloser(probe)
	checkUploadError(t, changeorders.ReadUpload(r, probe, probe), want)
}

func checkUploadError(t *testing.T, got, want error) {
	t.Helper()
	if got == nil || !errors.Is(got, want) || got.Error() != want.Error() || errors.Unwrap(got) != nil {
		t.Fatalf("got %v, want exact error %v", got, want)
	}
}

func TestUploadPartsEncodedChunked(t *testing.T) {
	t.Parallel()
	headers := typeLine + "Content-Encoding: gzip\r\nTransfer-Encoding: chunked\r\n\r\n"
	assertUntouched(t, uploadRequest(t, headers+chunkedUpload(uploadBody())), changeorders.ErrUploadMedia)
}

func chunkedUpload(body string) string {
	return fmt.Sprintf("%x\r\n%s\r\n0\r\n\r\n", len(body), body)
}

func TestUploadPartsTransfer(t *testing.T) {
	t.Parallel()
	body := uploadBody()
	for name, wire := range map[string]string{
		"fixed":   fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body),
		"chunked": "Transfer-Encoding: chunked\r\n\r\n" + chunkedUpload(body),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := uploadRequest(t, "content-type: \tApplication/OCTET-Stream \t\r\n"+wire)
			var display, saved bytes.Buffer
			if err := changeorders.ReadUpload(r, &display, &saved); err != nil {
				t.Fatal(err)
			}
			if display.String() != displayPart || saved.String() != savedPart {
				t.Fatal("staged parts differ")
			}
		})
	}
}

func TestUploadPartsErrors(t *testing.T) {
	t.Parallel()
	body := uploadBody()
	fixed := typeLine + fmt.Sprintf("Content-Length: %d\r\n", len(body))
	large := uploadRequest(t, typeLine+"Content-Length: 536870993\r\n\r\n")
	assertUntouched(t, large, uploadframe.ErrTooLarge)

	bad := uploadRequest(t, fixed+"\r\n"+body[:80]+"!"+body[81:])
	checkUploadError(t, changeorders.ReadUpload(bad, io.Discard, io.Discard), uploadframe.ErrDigest)
	short := uploadRequest(t, fixed+"\r\n"+body[:80])
	checkUploadError(t, changeorders.ReadUpload(short, io.Discard, io.Discard), uploadframe.ErrInvalid)
	broken := uploadRequest(t, fixed+"\r\n"+body)
	broken.Body = io.NopCloser(iotest.ErrReader(errPrivateUpload))
	checkUploadError(t, changeorders.ReadUpload(broken, io.Discard, io.Discard), uploadframe.ErrRead)
	stage := uploadRequest(t, fixed+"\r\n"+body)
	checkUploadError(t, changeorders.ReadUpload(stage, io.Discard, failedStage{}), uploadframe.ErrStage)
}

var errPrivateUpload = errors.New("private-upload-canary")

type failedStage struct{}

func (failedStage) Write([]byte) (int, error) {
	return 0, errPrivateUpload
}
