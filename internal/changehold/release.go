package changehold

import (
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
)

// ErrInvalidRelease reports a bad request, distinct from a damaged stored hold.
var ErrInvalidRelease = errors.New("invalid request to release a change hold")

// ReleaseRequest names the jobs the person saw, once per job even when more
// than one phase has a hold. The caller supplies neither a person nor a lease.
type ReleaseRequest struct {
	Jobs   []string
	Reason string
}

// Validate checks the request without reading the unit.
func (r ReleaseRequest) Validate() error {
	_, err := r.jobSet()

	return err
}

// CheckHolds compares the request with the holds of one unit under the
// transaction lock, at database time. It neither authorizes a person nor
// checks for competing writers. The caller must do both before release.
func (r ReleaseRequest) CheckHolds(rows []Row, u Unit, now time.Time) error {
	want, err := r.jobSet()
	if err != nil {
		return err
	}

	open, err := releaseJobs(rows, u, now)
	if err != nil {
		return err
	}
	if !maps.Equal(open, want) {
		return ErrChanged
	}

	return nil
}

func releaseJobs(rows []Row, u Unit, now time.Time) (map[string]struct{}, error) {
	open := make(map[string]struct{})
	running := false
	// Visit every row so a damaged row fails the read even after a live job.
	err := checkRows(rows, u, now, func(h *Hold, s Standing) bool {
		if h.Live(s.Lease, s.Now) {
			running = true
		} else if !h.Ended() {
			open[h.Job] = struct{}{}
		}

		return false
	})
	switch {
	case err != nil:
		return nil, err
	case running:
		return nil, ErrJobRuns
	case len(open) == 0:
		return nil, ErrNone
	default:
		return open, nil
	}
}

func (r ReleaseRequest) jobSet() (map[string]struct{}, error) {
	if len(r.Jobs) == 0 || strings.TrimSpace(r.Reason) == "" {
		return nil, fmt.Errorf("%w: name the jobs and give a reason", ErrInvalidRelease)
	}

	if err := audit.ValidateReason(r.Reason); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidRelease, err)
	}

	jobs := make(map[string]struct{}, len(r.Jobs))
	for _, id := range r.Jobs {
		if id == "" || !utf8.ValidString(id) || strings.TrimSpace(id) != id || ident.HasHidden(id) {
			return nil, fmt.Errorf("%w: missing or invalid job ID", ErrInvalidRelease)
		}
		if _, seen := jobs[id]; seen {
			return nil, fmt.Errorf("%w: name each job once", ErrInvalidRelease)
		}
		jobs[id] = struct{}{}
	}

	return jobs, nil
}
