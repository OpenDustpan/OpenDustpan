package errcode

const (
	// ClaimEnded reports a refused upload.
	ClaimEnded = "claim.ended"
)

func claimSpecs() []Spec {
	return []Spec{
		{Code: ClaimEnded, Meaning: "the claim already ended", Args: nil},
	}
}
