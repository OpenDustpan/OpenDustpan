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
	"net/http/httptest"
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

func (f forbiddenIO) StageDisplay([]byte) (int, error) {
	f.t.Fatal("staged display")
	return 0, io.ErrShortWrite
}

func (f forbiddenIO) StageSaved([]byte) (int, error) {
	f.t.Fatal("staged saved plan")
	return 0, io.ErrShortWrite
}

func assertUntouched(t *testing.T, r *http.Request, want error) {
	t.Helper()
	probe := forbiddenIO{t: t}
	r.Body = io.NopCloser(probe)
	checkUploadError(t, changeorders.ReadUpload(r, probe), want)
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

type responseStage struct {
	*httptest.ResponseRecorder
	forbiddenIO
}

func TestUploadPartsUnsafeStage(t *testing.T) {
	t.Parallel()
	body := uploadBody()
	wire := typeLine + fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)
	rec := httptest.NewRecorder()
	rec.Code = 0
	probe := forbiddenIO{t: t}
	both := responseStage{ResponseRecorder: rec, forbiddenIO: probe}
	for _, stage := range []changeorders.UploadStage{nil, both} {
		r := uploadRequest(t, wire)
		r.Body = io.NopCloser(probe)
		checkUploadError(t, changeorders.ReadUpload(r, stage), uploadframe.ErrStage)
	}
	if rec.Body.Len() != 0 || len(rec.Header()) != 0 || rec.Code != 0 {
		t.Fatal("changed the response")
	}
}

type testStage struct {
	display, saved       bytes.Buffer
	displayErr, savedErr error
}

func (s *testStage) StageDisplay(p []byte) (int, error) {
	if s.displayErr != nil {
		return 0, s.displayErr
	}
	return s.display.Write(p)
}

func (s *testStage) StageSaved(p []byte) (int, error) {
	if s.savedErr != nil {
		return 0, s.savedErr
	}
	return s.saved.Write(p)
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
			var stage testStage
			if err := changeorders.ReadUpload(r, &stage); err != nil {
				t.Fatal(err)
			}
			if stage.display.String() != displayPart || stage.saved.String() != savedPart {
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

	var corruptStage, shortStage, brokenStage testStage
	bad := uploadRequest(t, fixed+"\r\n"+body[:80]+"!"+body[81:])
	checkUploadError(t, changeorders.ReadUpload(bad, &corruptStage), uploadframe.ErrDigest)
	short := uploadRequest(t, fixed+"\r\n"+body[:80])
	checkUploadError(t, changeorders.ReadUpload(short, &shortStage), uploadframe.ErrInvalid)
	broken := uploadRequest(t, fixed+"\r\n"+body)
	broken.Body = io.NopCloser(iotest.ErrReader(errPrivateUpload))
	checkUploadError(t, changeorders.ReadUpload(broken, &brokenStage), uploadframe.ErrRead)
}

var errPrivateUpload = errors.New("private-upload-canary")

func TestUploadPartsStageFailures(t *testing.T) {
	t.Parallel()
	body := uploadBody()
	wire := typeLine + fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)
	var first, second testStage
	first.displayErr = errPrivateUpload
	second.savedErr = errPrivateUpload
	r := uploadRequest(t, wire)
	checkUploadError(t, changeorders.ReadUpload(r, &first), uploadframe.ErrStage)
	var remaining [len(savedPart)]byte
	if _, err := io.ReadFull(r.Body, remaining[:]); err != nil || string(remaining[:]) != savedPart {
		t.Fatal("read ahead after display failure")
	}
	if first.display.Len() != 0 || first.saved.Len() != 0 {
		t.Fatal("continued after display failure")
	}
	checkUploadError(t, changeorders.ReadUpload(uploadRequest(t, wire), &second), uploadframe.ErrStage)
	if second.display.String() != displayPart || second.saved.Len() != 0 {
		t.Fatal("unexpected staging after saved plan failure")
	}
}
