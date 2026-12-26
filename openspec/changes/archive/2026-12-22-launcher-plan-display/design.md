## Context

The output of a step goes through the masker to its log. The masker knows the
credentials of the step. It does not know the values of a plan.

## Decisions

1. **The server names the program.** The argument list is in the steps of the job,
   so a person can read what the launcher runs. The launcher has no rule for one
   tool.
2. **A pipe of the launcher for each version.** One way for each OpenTofu version
   is less code than two ways, and no file with the plan is in the checkout.
3. **No credentials.** The program reads a local plan file. An e2e run with the
   real CLI shows that it needs no token.
4. **The error output is dropped.** It can name values of the plan. The log names
   the program and its exit code, so a person can run it again.
5. **The end of the output is a fact and not a guess.** The launcher stops the read
   of a step some seconds after its end. For a log, a missing end is a small loss.
   A plan with a missing end would be wrong. So the launcher stores an output only
   when it read the end of the pipe.
6. **The file has no name.** The launcher removes the name at once. No later step
   can open it by a path, and nothing stays on the disk after a crash.

## Layers

| Input | Layer | Check | Hostile test |
| --- | --- | --- | --- |
| The program of an output | Job service | kind, no path, `validateArgs`, bound of all arguments | `TestValidateSteps` |
| The program of an output | Launcher, assignment | `validOutputProgram` | `TestValidOutputProgram`, `TestHostileOutputsFailClosed` |
| The program of an output | Launcher, start | `CheckCommand`, the user of the process | `TestCheckCommandRefusesTheProgramForm`, `TestAProgramThatDoesNotExist` |
| The content | Launcher, read | size limit, end of the pipe, not empty | `TestKeptOutputKnowsItsEnd`, `TestAFailedProgramStoresNoPlan` |

## Risks

A job of a unit whose image has no `tofu` on its path fails at the plan step
already, so the program adds no new need.
