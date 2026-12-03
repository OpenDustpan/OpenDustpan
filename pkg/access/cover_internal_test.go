package access

import (
	"errors"
	"testing"
)

// TestGrantCoveredRefusesAProofWithNoReach proves the fail-closed check of
// the store boundary: a grant that the service marked with a proof must
// carry the reach of the proof in its stored text. A store that runs no
// check finds no text and refuses the write.
func TestGrantCoveredRefusesAProofWithNoReach(t *testing.T) {
	t.Parallel()

	var base Grant

	g := base.withCoverProof(&coverProof{reach: nil, approved: true})

	if _, err := GrantCovered(g, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("GrantCovered with no stored reach: err = %v, want ErrInvalid", err)
	}
}

// TestDecodeApprovedReachRefusesAHostileText sends each text directly to
// the decoder, as if the row came from another version or a restored
// backup.
func TestDecodeApprovedReachRefusesAHostileText(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		text string
	}{
		{name: "not JSON", text: "no"},
		{name: "not an array", text: `{"action":"server:backup","object":"@server"}`},
		{name: "unknown field", text: `[{"action":"server:backup","object":"@server","extra":true}]`},
		{name: "trailing text", text: `[] []`},
		{name: "empty action", text: `[{"action":"","object":"@server"}]`},
		{name: "bad object", text: `[{"action":"server:backup","object":"not an object"}]`},
		{
			name: "unsorted",
			text: `[{"action":"server:read","object":"@server"},` +
				`{"action":"server:backup","object":"@server"}]`,
		},
		{
			name: "duplicate",
			text: `[{"action":"server:backup","object":"@server"},{"action":"server:backup","object":"@server"}]`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if _, err := DecodeApprovedReach(tc.text); !errors.Is(err, ErrInvalid) {
				t.Fatalf("DecodeApprovedReach(%q): err = %v, want ErrInvalid", tc.text, err)
			}
		})
	}
}

// TestGrantCoveredRoundTripsTheReach proves that the text that the store
// writes decodes back to the proof that the check approved.
func TestGrantCoveredRoundTripsTheReach(t *testing.T) {
	t.Parallel()

	reach, err := DecodeApprovedReach(`[{"action":"server:read","object":"@server"}]`)
	if err != nil || len(reach) != 1 {
		t.Fatalf("decode the reach: %v (%d pairs)", err, len(reach))
	}

	var base Grant

	g := base.withCoverProof(&coverProof{reach: reach, approved: true})

	text, err := ApprovedReachText(g)
	if err != nil {
		t.Fatalf("approved reach text: %v", err)
	}

	back, err := GrantCovered(base, text)
	if err != nil {
		t.Fatalf("grant covered by %q: %v", text, err)
	}

	if got := back.ApprovedReach(); len(got) != 1 || got[0] != reach[0] {
		t.Fatalf("round trip = %+v, want %+v", got, reach)
	}
}
