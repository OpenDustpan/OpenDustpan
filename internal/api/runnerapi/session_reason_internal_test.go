package runnerapi

import (
	"testing"

	"opendustpan.org/opendustpan/internal/api/refusal"
)

// TestSessionReasonCodesFitTheKeyBound checks that each reason code of a
// refused session exchange is inside the cut of the limiter key, and that the
// codes differ from each other. A longer code would be cut, and two codes with
// the same first bytes would share one key, so the entry of one would hide the
// other.
func TestSessionReasonCodesFitTheKeyBound(t *testing.T) {
	t.Parallel()

	codes := []string{
		sessionRefusedRelease, sessionRefusedBody, sessionRefusedHashHeader, sessionRefusedProofHeader,
		sessionRefusedProofKey, sessionRefusedUnknown, sessionRefusedExpired, sessionRefusedRetired,
		sessionRefusedStore, handoffRefusedBodyDecode, handoffRefusedTokenForm, handoffRefusedKey,
		handoffRefusedLauncherRelease, handoffRefusedChallenge, handoffRefusedNonce, handoffRefusedStale,
	}

	seen := map[string]bool{}

	for _, code := range codes {
		if code == "" || len(code) > refusal.MaxCodeBytes {
			t.Errorf("reason code %q has %d bytes, want 1 to %d", code, len(code), refusal.MaxCodeBytes)
		}

		if seen[code] {
			t.Errorf("reason code %q is used twice", code)
		}

		seen[code] = true
	}
}
