package errcode

// The codes of the launcher. A code is never removed and never changes its
// meaning.
const (
	// LauncherStepInvalid means that a launcher step argument list breaks a
	// bound or its program form is not valid.
	LauncherStepInvalid = "launcher.step-invalid"
)

// launcherSpecs are the codes of the launcher.
func launcherSpecs() []Spec {
	return []Spec{
		{
			Code:    LauncherStepInvalid,
			Meaning: "a launcher step argument list breaks a bound or its program form is not valid",
			Args:    nil,
		},
	}
}
