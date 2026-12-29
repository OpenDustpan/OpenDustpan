package problem_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/job"
)

var errUnitDriver = errors.New("driver: no such column in namespace beta")

// TestUnitRefusal proves that a failed read of the unit answers 503, that a
// missing unit answers 400, that no answer holds the text of the error, and
// that another failed check is no refusal of the unit.
func TestUnitRefusal(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{
			"failed read of the unit",
			fmt.Errorf(
				"%w: %w: %w: %w",
				job.ErrInvalid,
				job.ErrUnitOutsideFence,
				job.ErrCheckUnavailable,
				errUnitDriver,
			),
			http.StatusServiceUnavailable,
			errcode.JobCheckUnavailable,
		},
		{
			"missing unit",
			fmt.Errorf("%w: %w: %w", job.ErrInvalid, job.ErrUnitOutsideFence, errUnitDriver),
			http.StatusBadRequest, errcode.JobInvalid,
		},
		{"failed read of the gates", fmt.Errorf("%w: %w", job.ErrGateEnforced, job.ErrCheckUnavailable), 0, ""},
		{"another refusal", job.ErrInvalid, 0, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			p, ok := problem.UnitRefusal(tt.err)
			if ok != (tt.status != 0) || p.Status != tt.status || p.Code != tt.code {
				t.Fatalf("UnitRefusal = %d %q, %t; want %d %q", p.Status, p.Code, ok, tt.status, tt.code)
			}

			if strings.Contains(p.Message, "driver") || strings.Contains(p.Message, "beta") {
				t.Fatalf("message = %q, want no text of the error", p.Message)
			}
		})
	}
}
