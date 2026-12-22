package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
)

// Probe errors do not include document or driver data.
var (
	ErrProbeRateLimited = errors.New("too many probe starts")
	ErrProbeNotFound    = errors.New("probe not found")
	ErrProbeTimeout     = errors.New("the probe timed out")
	ErrProbeStale       = errors.New("the connection changed")
	ErrProbeStore       = errors.New("cannot access the probe store")
)

// ProbeRateLimitError gives the time until a start leaves the sliding minute.
type ProbeRateLimitError struct{ RetryAfter time.Duration }

func (*ProbeRateLimitError) Error() string { return ErrProbeRateLimited.Error() }
func (*ProbeRateLimitError) Unwrap() error { return ErrProbeRateLimited }

// ProbeInput binds a start to the document already in the connection store.
// A nil Pending starts an inline probe. Zero IfMatch means no current connection.
type ProbeInput struct {
	Pending *PendingDocument
	IfMatch int64
}

// ProbeIdentity returns the stable ID and document fingerprint for storage.
// Defense in depth: the store checks the document again against the row
// instead of trusting the caller to have read the right pending document.
func (in ProbeInput) ProbeIdentity() (ProbeRef, string, error) {
	p := in.Pending
	if in.IfMatch < 0 {
		return "", "", ErrInvalid
	}
	if p == nil {
		if in.IfMatch != 0 {
			return "", "", ErrInvalid
		}
		return ProbeRef(ident.NewID("probe-")), "", nil
	}
	if p.Probe.Validate() != nil || p.Spec.Version() != 1 {
		return "", "", ErrInvalid
	}
	if p.Version != int64(p.Spec.Version()) {
		return "", "", ErrProbeStale
	}
	return p.Probe, ProbeFingerprint(p.Probe, p.Spec.Marshal()), nil
}

// ProbeFingerprint binds a pending document to its probe, including when
// two documents use the same wire version.
func ProbeFingerprint(id ProbeRef, document []byte) string {
	sum := sha256.Sum256(append([]byte(string(id)+"\x00"), document...))
	return hex.EncodeToString(sum[:])
}

// CheckProbeStarts checks the six most recent starts in the sliding minute.
func CheckProbeStarts(now int64, starts []int64) error {
	if now <= 0 || len(starts) > 0 && starts[0] > now {
		return ErrProbeStore
	}
	// Defense in depth: the query reads at most six starts. A longer list
	// counts as over the limit, so that a changed query cannot open the limit.
	if len(starts) >= probeStartLimit {
		return &ProbeRateLimitError{
			RetryAfter: time.Minute - time.Duration(now-starts[probeStartLimit-1])*time.Millisecond,
		}
	}
	return nil
}

type (
	// CheckName identifies a probe step.
	CheckName string
	// CheckState is the state of a probe or one check.
	CheckState string
)

// States before a probe runs.
const (
	probeStartLimit            = 6
	checkAuth       CheckName  = "auth"
	CheckPending    CheckState = "pending"
	CheckCanceled   CheckState = "canceled"
)

// CheckResult holds only check metadata. The executor supplies fixed messages.
type CheckResult struct {
	Name                           CheckName
	State                          CheckState
	Took                           time.Duration
	InputTokens, OutputTokens      int
	StatusClass, Sentinel, Message string
}

// ProbeResult holds the state of the probe and each check.
type ProbeResult struct {
	ID     ProbeRef
	State  CheckState
	Checks []CheckResult
}

// NewProbeResult lists the checks before execution or after cancellation.
func NewProbeResult(id ProbeRef, state CheckState) ProbeResult {
	names := [...]CheckName{"reach", checkAuth, "tools", "tool-result", "transport", "usage", "reasoning", "cache"}
	result := ProbeResult{ID: id, State: state, Checks: make([]CheckResult, len(names))}
	for i, name := range names {
		result.Checks[i].Name = name
		result.Checks[i].State = state
	}
	return result
}

// Probes stores installation probe state. It never dispatches a model call.
// Start returns ErrProbeStale for a changed document or reused ID and
// ErrProbeRateLimited above six starts per minute. Get and Cancel return
// ErrProbeNotFound for an unknown ID. Cancel refuses a replacement document
// with ErrProbeStale. All operations return ErrProbeStore on storage failure.
type Probes interface {
	// RecordProbeUsage keeps the first row for a call, even after cancellation.
	// It returns ErrInvalid for a malformed call, ErrProbeNotFound for an
	// unknown probe and ErrProbeStore for a storage failure.
	RecordProbeUsage(ctx context.Context, rec ProbeUsage) error
	Start(ctx context.Context, in ProbeInput) (ProbeRef, error)
	Get(ctx context.Context, id ProbeRef) (ProbeResult, error)
	Cancel(ctx context.Context, id ProbeRef) error
}
