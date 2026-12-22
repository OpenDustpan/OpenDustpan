package errcode

// The codes of the area. A code is never removed and never changes its
// meaning.
const (
	// AgreementInvalidID is an ID of a recorded signing key or a recorded
	// bootstrap token that has another form.
	AgreementInvalidID = "agreement.invalid-id"
	// AgreementNotFound is an ID that names no recorded signing key or no
	// recorded bootstrap token.
	AgreementNotFound = "agreement.not-found"
)

// agreementSpecs are the codes of the record that each start compares itself
// with.
func agreementSpecs() []Spec {
	return []Spec{
		{
			Code:    AgreementInvalidID,
			Meaning: "the ID does not have the form of the ID of a recorded signing key or bootstrap token",
			Args:    nil,
		},
		{
			Code:    AgreementNotFound,
			Meaning: "no recorded signing key or bootstrap token has the ID",
			Args:    nil,
		},
	}
}
