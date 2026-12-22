package server

import (
	"net/http"

	"opendustpan.org/opendustpan/internal/api/apidesc"
)

// enrollmentCodeOperationLabels names the enrollment code routes in the
// description.
func enrollmentCodeOperationLabels() map[string]apidesc.Label {
	return map[string]apidesc.Label{
		apidesc.Pattern(http.MethodPost, enrollmentCodesPath): apidesc.Name("issueEnrollmentCode", tagEnrollmentCodes).
			WithStatus(http.StatusCreated).
			On(apidesc.KindServer).
			WithBodies(
				apidesc.Typed[issueEnrollmentCodeRequest]("IssueEnrollmentCodeRequest"),
				apidesc.Typed[issuedEnrollmentCodeResponse]("IssuedEnrollmentCode"),
			),
		apidesc.Pattern(http.MethodGet, enrollmentCodesPath): apidesc.Name("showEnrollmentCode", tagEnrollmentCodes).
			On(apidesc.KindServer).
			WithBodies(apidesc.NoBody, apidesc.Typed[enrollmentCodeResponse]("EnrollmentCode")),
		apidesc.Pattern(http.MethodDelete, enrollmentCodePath): apidesc.Name("revokeEnrollmentCode", tagEnrollmentCodes).
			WithStatus(http.StatusNoContent).
			On(apidesc.KindServer).
			WithBodies(apidesc.NoBody, apidesc.NoBody),
	}
}
