## 0. Check against the code first

- [ ] 0.1 Check the code first. Read each fact of "What main lacks" and run its proof command. Make sure that the setting `allow-tls12` of the core change is in `internal/cli/settings.go`. Check: the pull request body lists the differences between this text and the code.

## 1. Failing tests

Each security test below sends hostile input to one layer, as if the other layers failed (ADR 250). Each guard has a mutant: remove the guard and the named test fails. The pull request body lists each mutant and the test that kills it. The pull request holds security code and gets the Opus security review (rev2) on the exact head before it is queued. A new push needs a new verdict.

- [ ] 1.1 SECURITY. Write the backup client tests in the NEW file `internal/cli/client/tls_policy_test.go`. A test server with the maximum version TLS 1.2. Rows:
  - No flag and no CA file. Result: refused.
  - No flag and a CA file. Result: refused.
  - The flag and a CA file. Result: passes.
  Each refusal wraps the version sentinel of the core change and names the host and port and `--allow-tls12`. Add a row for the readiness probe against a local TLS 1.2 server (refused). Check: the refusal rows fail on main, because the plain client allows TLS 1.2. Mutants: the plain client path kept, the version from the policy replaced with TLS 1.2, the probe version replaced with TLS 1.2.
- [ ] 1.2 SECURITY. Write the inventory client tests in the NEW file `internal/cli/tls_policy_test.go`, with the same rows. Add a row for `--allow-tls12=yes` on `opendustpan collection list`, which gives a usage error that names the flag. Check: the refusal rows fail on main. Mutant: the plain client path kept.

## 2. Implementation

- [ ] 2.1 SECURITY. In `internal/cli/client/backup.go`, add the NEW parameter `allowTLS12` to the backup client function. Build the transport in all cases. Set the minimum version from the policy for the server host and port, and wrap a handshake error with the flag name. Bind the flag next to the CA file flag and pass it in `internal/cli/client/backup_check.go`, `internal/cli/client/upgrade_check.go`, `internal/cli/client/restore.go`, `internal/cli/client/doctor_remote.go`, `internal/cli/client/audit_chain.go`, `internal/cli/client/store_check.go`, `internal/cli/client/namespace.go` and `internal/cli/client/backup.go`. Check: the tests of task 1.1 pass.
- [ ] 2.2 SECURITY. In `internal/cli/collection.go`, add the NEW parameter `allowTLS12` to the inventory client function, with the same transport as task 2.1. Bind the flag in `internal/cli/collection.go` and `internal/cli/runner_pools.go`, and pass it through the connection value. Set the new field in each keyed literal of the connection value in `internal/cli/collection.go`, `internal/cli/placement.go` and `internal/cli/runner_pools.go`. Update the callers that the compiler names. Check: the tests of task 1.2 pass.
- [ ] 2.3 SECURITY. In `internal/cli/client/health.go`, set TLS 1.3 as the minimum version of the readiness probe. Keep the comment on the off certificate check. Check: the probe row of task 1.1 passes.
- [ ] 2.4 In `docs/reference/configuration.md`, add `--allow-tls12` to each row of the client command table. The table is generated from the settings of each command declaration. So add `allow-tls12` to the settings of each client command that takes `--ca-file`, in `internal/cli/namespace_create.go`, `internal/cli/collection.go`, `internal/cli/placement.go`, `internal/cli/runner_pools.go`, `internal/cli/backup.go`, `internal/cli/backup_check.go`, `internal/cli/restore.go`, `internal/cli/store_check.go`, `internal/cli/upgrade_check.go` and `internal/cli/audit_chain.go`. Add a sentence that names the variable and links the reference page of the change tls-version-policy-core. Write the sentence in `writeClients` in `internal/cli/reference.go`. Regenerate `docs/reference/configuration.md` with `go test ./internal/cli/ -run TestConfigurationReference -update`. Do not edit that file by hand. Add the CLI to the list of covered connections on that page. Check: `make docs-lint` passes.
- [ ] 2.5 Run `make test-changed`. Check: it passes. `rg -n 'tls.VersionTLS12' internal/cli --glob '*.go'` prints nothing. The pull request body lists each mutant and the test that kills it.
