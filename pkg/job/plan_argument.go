package job

import (
	"path/filepath"
	"strings"
)

const (
	tofuExecutable  = "tofu"
	tofuPlanCommand = "plan"
)

// PlanArgument returns the index of the word plan in the argument list of tofu plan,
// or 0 for any other list. Only global options, such as -chdir=DIR, can be before
// it.
func PlanArgument(args []string) int {
	if len(args) == 0 || filepath.Base(args[0]) != tofuExecutable {
		return 0
	}

	for i, arg := range args[1:] {
		if arg == tofuPlanCommand {
			return i + 1
		}

		if !strings.HasPrefix(arg, "-") {
			return 0
		}
	}

	return 0
}
