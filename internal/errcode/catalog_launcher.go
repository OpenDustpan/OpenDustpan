package errcode

// The codes of the launcher. A code is never removed and never changes its
// meaning.
const (
	// LauncherStepInvalid means that a step breaks a rule of the launcher:
	// its argument list or its program.
	LauncherStepInvalid = "launcher.step-invalid"
)

// launcherSpecs are the codes of the launcher.
func launcherSpecs() []Spec {
	return []Spec{
		{
			Code:    LauncherStepInvalid,
			Meaning: "a step breaks a rule of the launcher: its argument list or its program",
			Args:    nil,
		},
	}
}
