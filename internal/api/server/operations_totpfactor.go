package server

import (
	"net/http"

	"opendustpan.org/opendustpan/internal/api/apidesc"
)

// totpFactorOperationLabels names the TOTP factor routes in the description.
func totpFactorOperationLabels() map[string]apidesc.Label {
	return map[string]apidesc.Label{
		apidesc.Pattern(http.MethodPost, totpEnrollPath): apidesc.Name("enrollTOTPFactor", tagFactors).
			WithStatus(http.StatusCreated).
			On(apidesc.KindCaller).
			WithBodies(
				apidesc.Typed[enrollTOTPRequest]("EnrollTOTPFactorRequest"),
				apidesc.Typed[enrolledTOTPResponse]("EnrolledTOTPFactor"),
			),
		apidesc.Pattern(http.MethodPost, totpConfirmPath): apidesc.Name("confirmTOTPFactor", tagFactors).
			WithStatus(http.StatusNoContent).
			On(apidesc.KindCaller).
			WithBodies(apidesc.Typed[confirmTOTPRequest]("ConfirmTOTPFactorRequest"), apidesc.NoBody),
		apidesc.Pattern(http.MethodDelete, totpPath): apidesc.Name("removeTOTPFactor", tagFactors).
			WithStatus(http.StatusNoContent).
			On(apidesc.KindCaller).
			WithBodies(apidesc.NoBody, apidesc.NoBody),
		apidesc.Pattern(http.MethodGet, ownFactorsPath): apidesc.Name("listOwnFactors", tagFactors).
			On(apidesc.KindCaller).
			WithBodies(apidesc.NoBody, apidesc.Typed[factorsResponse]("OwnFactors")),
	}
}
