package errcode

// The codes of the execution settings of a unit.
const (
	// ExecutionImageUnsupported means that the execution block names an image and no runner can start it.
	ExecutionImageUnsupported = "execution.image-unsupported"
	// ExecutionInvalid means that the execution block of the source is not valid.
	ExecutionInvalid = "execution.invalid"
	// ExecutionLimit means that the execution block of the source is above the limit.
	ExecutionLimit = "execution.limit"
	// ExecutionPlanRevision means that the profile revision of the job cannot be used any more.
	ExecutionPlanRevision = "execution.plan-revision"
	// ExecutionSourceMissing means that the source of the execution settings does not exist or has no block.
	ExecutionSourceMissing = "execution.source-missing"
	// ExecutionStoredSteps means that the unit stores custom steps and selects a source.
	ExecutionStoredSteps = "execution.stored-steps"
)

// executionSpecs are the codes of the execution settings of a unit.
func executionSpecs() []Spec {
	return []Spec{
		{
			Code:    ExecutionImageUnsupported,
			Meaning: "the execution block names an image, and no runner of this version starts a container",
			Args:    nil,
		},
		{Code: ExecutionInvalid, Meaning: "the execution block of the source is not valid", Args: nil},
		{Code: ExecutionLimit, Meaning: "the execution block of the source is above the limit", Args: nil},
		{
			Code:    ExecutionPlanRevision,
			Meaning: "the profile revision that the job fixed is retracted or deleted",
			Args:    nil,
		},
		{
			Code:    ExecutionSourceMissing,
			Meaning: "the source of the execution settings does not exist or has no execution block",
			Args:    nil,
		},
		{
			Code:    ExecutionStoredSteps,
			Meaning: "the unit stores custom steps and selects a source of the execution settings",
			Args:    nil,
		},
	}
}

// ExecutionCode returns the code of reason, the reason of a refusal of execution settings. A
// reason that this version does not know gives no code.
func ExecutionCode(reason string) string {
	const area = "execution."

	switch code := area + reason; code {
	case ExecutionImageUnsupported, ExecutionInvalid, ExecutionLimit, ExecutionPlanRevision, ExecutionSourceMissing,
		ExecutionStoredSteps:
		return code
	default:
		return ""
	}
}
