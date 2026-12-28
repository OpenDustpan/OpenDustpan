package problem_test

import (
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errAppend is a failed append that is not an outage.
var errAppend = errors.New("append: driver detail")

// TestAuditLostKeepsOnlyAnOutage checks that the error of a lost audit entry
// names an outage and no other cause, so no class of an API can turn the cause
// into another answer.
func TestAuditLostKeepsOnlyAnOutage(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		cause  error
		outage bool
	}{
		{fmt.Errorf("append: %w", namespace.ErrUnavailable), true},
		{fmt.Errorf("append: %w", namespace.ErrFenced), false},
		{fmt.Errorf("append: %w", namespace.ErrNotFound), false},
		{errAppend, false},
	} {
		got := problem.AuditLost(tc.cause)
		if !errors.Is(got, problem.ErrAuditLost) || errors.Is(got, namespace.ErrUnavailable) != tc.outage {
			t.Errorf("AuditLost(%v) = %v, want ErrAuditLost and outage %v", tc.cause, got, tc.outage)
		}

		if !tc.outage && errors.Is(got, tc.cause) {
			t.Errorf("AuditLost(%v) names the cause", tc.cause)
		}
	}
}
