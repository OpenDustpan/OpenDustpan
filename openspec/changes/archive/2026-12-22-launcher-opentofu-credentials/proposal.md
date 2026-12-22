# Give OpenTofu the server credentials of a tool step

## Why

A runner operator wants a job to run `tofu plan` on a runner. Today the launcher asks for the job token and serves the helper socket, but it writes no OpenTofu configuration. OpenTofu then never calls the helper, and it gives no error for that. The user sees only that OpenTofu cannot sign in to the server.

Evidence on main: `rg -n "OpenTofuConfig\(\)" pkg cmd --glob '!*_test.go'` finds only the definition in (read only) `pkg/launcher/credentials.go`.

Issue: #2525.

## What changes

- For a tool step of an OpenTofu job, the launcher writes `tofu.tfrc` in the directory of the step and sets `TF_CLI_CONFIG_FILE` to its path.
- The launcher links itself as `terraform-credentials-dustpan` in the OpenTofu plugin directory of the home of the steps.
- The launcher refuses the step when another program could answer in place of the helper, when the step user cannot run the launcher binary, and when it does not know the tool of the job.

Not in this change: the files of Pulumi and of git, the files of a profile, and what a job token may do on the server.

## Evidence for the design

A test with the real OpenTofu 1.10.10, 1.11.14 and 1.12.12 on Linux, with a script in place of the helper, gave the same result for each version:

| Layout in the home | Program that OpenTofu starts |
| --- | --- |
| A link in `.terraform.d/plugins` | The link |
| A link in `.terraform.d/plugins/linux_amd64` | The link |
| A link in `$XDG_CONFIG_HOME/opentofu/plugins` | None, and no error |
| A link in `$XDG_DATA_HOME/opentofu/plugins`, with the variable set | The link |
| A link in `.local/share/opentofu/plugins`, with the variable not set | None, and no error |
| No helper | None, and no error |
| The link, and `terraform-credentials-dustpan_v9.9.9` in the same directory | The file with the version |

The last row is an attack: the steps of a phase share one home. A hook step gets no credential, but it could leave such a file and get the socket of the next tool step.

## ADR check

- ADR 134 decision 7 (owner): "The launcher writes a CLI configuration that names the credentials helper `dustpan` and nothing else (`launcher.OpenTofuConfig`), and links itself as `terraform-credentials-dustpan` in the plugin directory of the home of the step." and "The variable `TF_CLI_CONFIG_FILE` names the configuration." This change does that. The table above answers the open question of ADR 134 about the plugin directory: OpenTofu finds the helper there, and needs no other path.
- ADR 134 decision 7 (owner): "A step of the role `hook` gets nothing." The launcher gives a hook step no file, no variable and no socket. This does not make a hook step safe for untrusted code: see the limit in the design.
- ADR 250: each layer has its own check and its own test. See the design.

## Open questions

none

Considered:

- Is the link removed at the end of the step? No. It holds no credential, and the helper answers only over the socket, which is gone. A later tool step accepts the link only when its target is the launcher.
- Does the launcher remove a planted file? No. It refuses the step and names the file, so that the user sees it.
- A second pass by a model of another provider did not run. The pull request says so.
