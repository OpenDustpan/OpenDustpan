# Design

The step child gets two operations: `check` looks at a directory or a file that an earlier child made, and `plugins` makes `.pulumi/plugins` in the home of the steps and links it into the Pulumi home of the step. `mkdir` and `write` accept `pulumi-home` and `credentials.json`. The token goes to the child over its standard input.

With no step user, the launcher does the same work in its own process, as before.

| Layer | Test |
| --- | --- |
| The child refuses an argument list off the allowlist | `TestStepChildRefuses` |
| A second child checks the type, the mode, the owner and the group | `TestStepChildChecksAnEntry`, `TestStepIdentityChildChecksEntries` |
| A link in place of the plugin directory is refused | `TestStepChildPluginCacheRefusesALink` |
| A step with no job token is refused | `TestAddToolFilesRefusesAnEmptyToken` |
| The token is masked in the log, and the home is gone after the step | `TestToolStepGetsThePulumiHome` |
| Each file works with the two capabilities of a launcher | `TestStepFilesWithLauncherCapabilities` |
| A step cannot name another credentials file | `TestAddToolFilesPulumiVariables` |
| A home or a step directory that a step replaced with a link is refused | `TestOpenOwnedRefusesALink`, `TestStepIdentityRefusesAMovedDirectory` |
| The credentials go also from a directory with no permission | `TestStepIdentityRemovesLockedDirectories` |

Limit: a hook step can put a program in the shared plugin directory, and a later tool step can run it. It can also change the code in the checkout, with the same result. The user documentation says so.
