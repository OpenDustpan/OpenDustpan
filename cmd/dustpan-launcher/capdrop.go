package main

import (
	"log/slog"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// dropWithoutStepUser drops the capabilities of the launcher when it has no
// step user. A launcher with a step user keeps its sets: it needs CAP_SETUID
// and CAP_SETGID, and the run package checks that it holds nothing else.
//
// An error of the drop ends the launcher before it reads the handoff, so no
// step starts with a capability of the launcher.
func dropWithoutStepUser(step *launcher.StepUser, log *slog.Logger, drop func() error) launcher.ExitCode {
	if step != nil {
		return launcher.ExitOK
	}

	if err := drop(); err != nil {
		log.Error("drop the capabilities of the launcher", slog.Any("error", err))

		return launcher.ExitSandbox
	}

	return launcher.ExitOK
}
