package runnerapi_test

import (
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// Even a store that retries after a stream error and then returns success
// cannot turn a failed upload into an accepted report.
func TestSweepReportFailsClosedOnCutStream(t *testing.T) {
	t.Parallel()
	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			s, log := newSweepEnvWith(t, b, func(r io.Reader) error {
				data, err := io.ReadAll(r)
				if !errors.Is(err, iotest.ErrTimeout) || string(data) != reportLine {
					t.Errorf("first read = %d bytes, %v, want the report and a timeout", len(data), err)
				}
				retry, retryErr := io.ReadAll(r)
				if !errors.Is(retryErr, iotest.ErrTimeout) || len(retry) != 0 {
					t.Errorf("retry = %d bytes, %v, want no data and the same timeout", len(retry), retryErr)
				}

				return nil
			})
			signed := sha256.Sum256([]byte(reportLine))
			status, body := runnerapi.SweepReportPut(
				t.Context(),
				s.handler,
				sweepSessionOf(s),
				runnerapi.SweepReportCall{
					Signed: signed[:], Body: iotest.TimeoutReader(strings.NewReader(reportLine)), Length: -1,
				},
			)
			if status != http.StatusUnauthorized || errorCode(t, body) != protocol.ErrorBadProof {
				t.Fatalf("report after a read error = %d %s, want 401 bad-proof", status, body)
			}
			requireSweepRefusal(t, s, log.sweepRefusals())
		})
	}
}
