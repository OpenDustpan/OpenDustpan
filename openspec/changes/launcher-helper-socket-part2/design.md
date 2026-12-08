## Context

This change holds the step wiring of `launcher-helper-socket`. The design of that change (`openspec/changes/launcher-helper-socket/design.md`) is the design of this change: "The step directory and the socket path", "Who binds the socket", "The removal of the step directory", "Contract" and "Layers". This file does not repeat it.

## Decisions

1. The order of a tool step is: ask for the credentials, make `profile/` and each file in a child with the step credential, bind the socket in a child, start the helper, set the variables, add the contents to the masks, start the step. A failure before the step start fails the step and starts no later step.
2. A step of another role does none of this. The helper starts only for the role `tool`, so a hook step has no socket to find.
3. At the step end the launcher closes the listener, waits for the open connections, and then calls the removal of `launcher-step-user`. The removal runs in a child with the step credential. A failed removal gives `ErrStepDirRemove` and starts no later step.
4. The launcher adds no capability. The call of `runner.CheckLauncherCapabilities` after `newStepIdentity` is in part 1 with its test, and its reason text stays.

## Layers (defense in depth)

Each layer stops the attack alone. The tests of this change send hostile input to one layer as if the others failed: the child that makes the files has the step credential (no `fchown`); the helper checks the peer user for each connection; the hook step never gets the helper; the removal runs in the child.

## Risks

A step wiring that starts the helper for the wrong role gives a hook step a credential. Task 1.1 holds the removal test for it.
