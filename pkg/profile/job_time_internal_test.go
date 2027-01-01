package profile

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestJobInTimeKeepsTheCause ends work after and before the time limit, with each
// kind of result. Only work that is too slow is a limit: a denial stays a denial,
// and a store that does not answer stays a failure of the server.
func TestJobInTimeKeepsTheCause(t *testing.T) {
	t.Parallel()

	const late, early = MaxOpenTime + time.Second, time.Second

	denied := fmt.Errorf("profile attachment pat-1: %w", ErrAttachmentAuthority)
	gone := fmt.Errorf("read profile: %w", namespace.ErrUnavailable)

	for name, row := range map[string]struct {
		took   time.Duration
		result error
		want   error
		limit  bool
	}{
		"a late denial":          {late, denied, ErrAttachmentAuthority, false},
		"a late outage":          {late, gone, namespace.ErrUnavailable, false},
		"a late success":         {late, nil, ErrLimit, true},
		"a late end of the time": {late, context.DeadlineExceeded, ErrLimit, true},
		"an early success":       {early, nil, nil, false},
		"an early denial":        {early, denied, ErrAttachmentAuthority, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				err := jobInTime(t.Context(), func(context.Context) error {
					<-time.NewTimer(row.took).C

					return row.result
				})
				if !errors.Is(err, row.want) || errors.Is(err, ErrLimit) != row.limit {
					t.Errorf("jobInTime = %v, want %v", err, row.want)
				}
			})
		})
	}
}
