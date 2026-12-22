package agent

import (
	"math"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
)

// ProbeUsageOrigin is the origin of each row of the probe ledger.
const ProbeUsageOrigin = "probe"

// ProbeUsage records one model call. At is the call time in milliseconds.
// Only tools and cache can make two calls. Attempts start at one.
type ProbeUsage struct {
	Probe             ProbeRef
	Check             CheckName
	Attempt           int64
	Model             string
	ProviderRequestID string
	Usage             Usage
	At                time.Time
}

// Defense in depth: apply the model adapter's request ID allowlist even
// when a caller supplies the record directly. An absent header is valid.
var probeRequestID = regexp.MustCompile(`^[a-zA-Z0-9._:-]{0,128}$`)

// Validate checks the call key and the values from the provider.
func (r ProbeUsage) Validate() error {
	if r.Probe.Validate() != nil || !r.validAttempt() || !r.validModel() ||
		!probeRequestID.MatchString(r.ProviderRequestID) {
		return ErrInvalid
	}
	// RFC 3339 has no year above 9999. The bound also keeps the time in the
	// range of the millisecond column.
	if r.At.Before(time.UnixMilli(1)) || r.At.UTC().Year() > 9999 {
		return ErrInvalid
	}
	// Leave room to add all four counts for all seven calls in an int64.
	const maxCalls, countsPerCall = 7, 4
	const maxProbeCount = math.MaxInt64 / (maxCalls * countsPerCall)
	u := r.Usage
	for _, n := range [...]int64{u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens} {
		if n < 0 || n > maxProbeCount {
			return ErrInvalid
		}
	}
	return nil
}

func (r ProbeUsage) validModel() bool {
	return len(r.Model) <= 1024 && utf8.ValidString(r.Model) && strings.TrimSpace(r.Model) != "" &&
		!ident.HasHidden(r.Model)
}

func (r ProbeUsage) validAttempt() bool {
	switch r.Check {
	case "tools", "cache":
		return r.Attempt == 1 || r.Attempt == 2
	case checkAuth, "tool-result", "reasoning":
		return r.Attempt == 1
	default:
		return false
	}
}
