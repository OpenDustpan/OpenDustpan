package errcode

// Errors for access to an uploaded plan.
const (
	UploadForbidden          = "upload.forbidden"
	UploadUnavailable        = "upload.unavailable"
	UploadPlanRequired       = "upload.plan-required"
	UploadUnavailableService = "upload.unavailable-service"
)

func uploadSpecs() []Spec {
	return []Spec{
		{Code: UploadForbidden, Meaning: "The caller cannot upload a plan.", Args: nil},
		{Code: UploadUnavailable, Meaning: "The unit is unavailable.", Args: nil},
		{Code: UploadPlanRequired, Meaning: "The caller needs unit:run-plan.", Args: nil},
		{Code: UploadUnavailableService, Meaning: "A service for the upload is unavailable.", Args: nil},
	}
}
