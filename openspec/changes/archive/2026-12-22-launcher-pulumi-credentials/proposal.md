# Give Pulumi the server credentials of a tool step

## Why

A tool step of a Pulumi job starts with no address and no credentials for the server. The Pulumi CLI does not use the helper socket. It would use a credentials file that an earlier step left in the home, or fail.

A second problem hides behind it: with a separate step user, the launcher cannot write any file of a profile. The launcher holds only CAP_SETUID and CAP_SETGID, and `mkdirProfile` and `checkProfileFile` open the directory of the step user in the launcher process. A run of `TestStepIdentityWriteProfile` with these two capabilities fails with "permission denied". The tests run as root with all capabilities, so they do not show it.

Issue: #2525.

## What changes

- For a tool step of a Pulumi job, the launcher makes a Pulumi home directory with the credentials file in the directory of the step, and sets `PULUMI_HOME` and `PULUMI_BACKEND_URL`.
- It sets `PULUMI_CREDENTIAL_STORE=plaintext` and `PULUMI_CREDENTIAL_HELPER=none`.
- The Pulumi home links to one plugin directory in the home of the steps.
- The launcher refuses a tool step when the server gives no job token.
- A child of the step user does the second check of each directory and file, in place of the launcher.

## Evidence for the design

The real Pulumi CLI 3.200.0 and 3.282.0 with a local HTTP server in place of the server, command `pulumi whoami`:

| Case | 3.200.0 | 3.282.0 |
| --- | --- | --- |
| `accessTokens` and `current` only (the file on main) | Sends the token | "this command requires logging in", no request |
| The same with `accounts` | Sends the token | Sends the token |
| A program `pulumi-credential-helper` on the `PATH`, no variable | Not started | Started |
| The same with `PULUMI_CREDENTIAL_HELPER=none` | Not started | Not started |
| `PULUMI_CREDENTIALS_PATH` names another file | Sends the token of that file | Sends the token of that file |
| A link as `plugins` in the Pulumi home | The plugin goes to the target | The plugin goes to the target |

The plugin `random` 4.16.7 alone has 71 MB. Without the link, each step would download it again to the memory volume. Releases between these two were not tested.

## ADR check

- ADR 134 decision 7 (owner): "The launcher writes the credentials file of a Pulumi home directory, with the server URL and the job token (`launcher.PulumiCredentials`). `PULUMI_HOME` names the directory, and `PULUMI_BACKEND_URL` the server." This change does that. The two other variables make the CLI read this file.
- ADR 134 decision 7 (owner): "with mode 0600 for files and 0700 for directories, and deletes that directory when the step ends."
- ADR 250: the second check of an entry stays, and moves to a process that can do it.

## Open questions

none

Considered:

- The credential helper of the new CLI releases would keep the token in the memory of the launcher. It is marked experimental and the older releases do not have it. ADR 134 names the file.
- A second pass by a model of another provider did not run. The pull request says so.
