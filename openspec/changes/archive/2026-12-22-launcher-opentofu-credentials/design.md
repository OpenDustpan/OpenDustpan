# Design

The step child (like `pkg/launcher/stepchild/bind.go`) makes both files, because the launcher has no permission on a directory of the step user. It gets one new operation, `link <home>`, and `write` accepts `. tofu.tfrc`. The program of the link is the program of the child itself. It is not an argument, so no argument can name another program.

A new home for each tool step would need no search for a planted file. It is not used: a hook step that fills a cache in the home, for example the module cache of Go, would then have no effect on the tool step, and a home on the memory volume could use all of its memory.

## Layers and their tests

| Layer | Test |
| --- | --- |
| The child refuses an argument list off the allowlist | `TestStepChildRefuses` |
| The child refuses each planted helper and each link in the path | `TestLinkHelperRefusesAPlantedHelper` |
| The child refuses a program that the step user cannot run | `TestLinkHelperRefusesTheProgram` |
| The child checks the type, the mode and the owner of a new file before it writes | `TestStepChildWriteChecksTheOwner`, `TestCheckNewFile` |
| The child refuses a program that the step user can replace | `TestStepIdentityRefusesAReplaceableLauncher` |
| A helper that a step leaves after the link exists is refused | `TestLinkHelperRefusesALaterPlant` |
| The launcher refuses a step that names a second plugin directory | `TestAddToolFilesRefusesASecondPluginDirectory` |
| The launcher refuses an unknown tool | `TestAddToolFilesRefusesAnUnknownTool` |
| The launcher refuses a second value of the variable | `TestAddToolFilesRefusesASecondVariable` |
| A hook step cannot plant a helper for the next tool step | `TestToolStepRefusesAPlantedHelper` |

## Limit

A hook step and a tool step have the same user, the same home and the same checkout. The security review got the token of a tool step in two ways that this change does not stop: a provider that a hook step puts in `.terraform.d/plugins`, which `tofu init` uses as a mirror, and a git hook that a hook step names in `.gitconfig`. A change of the code in the checkout gives the same result. The user documentation says so. A home for each tool step would stop the first two and not the third.
