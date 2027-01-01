---
version: 2
---

Issue: #6283. It depends on #6194, which gives the result of a restore the counts for the runners.

## Why

**Persona: operator.** An operator needs to know which records changed after the backup, which protections stay in force and which conflicts need repair.

ADR 461 was accepted on 31 December 2026. Its preservation and quarantine decisions govern the restore. This change reports differences before the swap and in its transaction. A difference alone says nothing about restored access.

The user path:

1. **Check.** Run `opendustpan restore --backup <id> --check-only`. The counts show ended or changed records and stops set since the backup.
2. **IP allowlist.** The check compares the address ranges of the IP allowlists in both directions: whether the live list allows addresses that the backup does not, and the reverse. It also says when the IP allowlist after the restore would shut the operator out. It names the start option `--ip-allowlists=false`. So the operator learns it before the restore, not after it.
3. **Restore.** The operator runs the same command without `--check-only`. The command prints the same lines when the check of the server is complete. The restore does not stop for them.
4. **Result.** The answer of the ended restore holds the counts again, from the transaction that replaced the data. One audit entry holds them.
5. **Console.** `GET /api/dustpan/v1/restores/{id}` holds the same data for the console.
6. **Docs page.** `docs/guides/backup-restore-upgrade.md` says what each count means and which list to compare.

What the person may see, and the one command that helps:

| Case | What the answer says | The command that helps |
| --- | --- | --- |
| Records ended or changed since the backup | `endedSinceBackup` counts in `comparison` | `opendustpan restore --backup <id> --check-only` |
| Stops set since the backup | `setSinceBackup` counts include preserved stops | The same |
| The effective installation list excludes the caller | `ip-allowlist-excludes-caller` | Start the server with `--ip-allowlists=false` |
| The IP allowlist after the restore is on and empty, or does not decode | The warning `ip-allowlist-excludes-everyone` | The same |
| The installation never held a namespace | `comparison.state` is `no-live-data`, and there is no count | `GET /api/dustpan/v1/restores/{id}` |

Evidence:

- Four end-to-end cases on SQLite and PostgreSQL document the earlier behavior: a deleted sharing rule, a disabled and a deleted trigger, a revoked release, and a workspace that left its collection. Each works again after a restore. They are in the local commit 8278ecc107effe8d187d9f218f478333efc45fad. #6270 and #6271 list the other records, which come from reading the code.
- The answer of a restore has no field for these records. Proof: `rg -n 'json:"' internal/api/server/restores.go` shows `preBackupFound`, `notHeld`, `runners` and `devData`, and none that compares other records.
- The start option exists and turns the lists off. Proof: `docs/guides/ip-allowlists.md`, "Lock-out recovery": "restart the server with `--ip-allowlists=false`". `pkg/dustpan/ipallow.go` (func checker) allows each address when the switch is off, and `pkg/dustpan/settings_resource.go` gives the option to the settings service as the static value of the switch.
- An empty list denies each address. Proof: `pkg/dustpan/ipallow.go` (func installationChecker), "An empty list denies every request too."

## What Changes

- A NEW package `internal/store/restorecompare`. It holds the list of the kinds and builds one read for both SQL stores. The read counts in the database, so no row of the backup or of the live data comes into the memory of the server.
- A NEW field `Comparison` of `backup.DevStripReport`, next to `Runners`. The check step sets it from the staged data. The swap sets it again in its transaction, before applying preservation rules. The value of the swap replaces the value of the check.
- NEW counts for the IP allowlists, in both directions, in the same field.
- A NEW field `comparison` in the answer of `GET /api/dustpan/v1/restores/{id}`.
- Warn on `ip-allowlist-excludes-caller` or `ip-allowlist-excludes-everyone` only when the effective installation list requires it.
- One NEW audit entry `restore:compare-with-live-data` in `@server` for each restore that replaced the data. It holds the state and the two counts of each kind that has one above zero.
- The input of a restore holds the client address of the caller, as the IP allowlist sees it. The check needs it.
- `opendustpan restore` prints the lines after the check and after the restore.
- The restore guide has a section for the counts and the IP allowlist.

### Kinds

“Ended” compares the original staged records with live records. “Set” counts active live stops missing from or different in that backup. Count before applying preservation rules, then report the counts alongside the outcome. A stop on a surviving object stays. A removed object loses its stop with it. An incomparable policy needs restricted repair.

Each restore compares these kinds:

| Kind | Count | A record counts when |
| --- | --- | --- |
| `agent-egress-allowlist` | ended | The backup allows a host or an address range that the live data does not |
| `proxy-rules` | ended | The rules of a namespace, a stack or a workspace differ, or the live data has none |
| `collection-members` | ended | A shared stack or workspace has different collection IDs. Keep the live collection. When replacing access tables, quarantine the mismatch, suppress the backup grants through that collection and list it for restricted repair |
| `output-sharing-rules` | ended | The live data does not hold the rule, or one of its outputs |
| `triggers` | ended | The backup has it enabled, and the live data has it disabled or not at all |
| `registry-releases` | ended | The backup has it published, and the live data has it retracted, revoked or not at all |
| `registry-keys` | ended | The live data does not hold the key |
| `notification-sinks` | ended | The live data does not hold it, or holds it with another address |
| `notification-subscriptions` | ended | The backup has it active, and the live data has it suspended or not at all |
| `git-host-connections` | ended | The live data does not hold it |
| `freezes` | set | The active live freeze differs from the backup |
| `manual-locks` | set | The active live lock differs from the backup |
| `gates` | set | The live gate, approval rule or default, ownership rule or access limit differs from the backup |

Only a restore that replaces the access tables compares these kinds too:

| Kind | Count | A record counts when |
| --- | --- | --- |
| `access-tokens`, `principals`, `temporary-administrators`, `sign-in-providers` | ended | The backup has it active, and the live data has it ended, disabled or not at all |
| `grants`, `group-members` | ended | The backup has it active, and the live data has it ended or not at all |
| `trust-rules`, `git-host-installations`, `git-host-account-links` | ended | The live data does not hold it, or holds it for another namespace or principal |
| `passwords`, `passkeys`, `totp-factors` | ended | The live data does not hold it, holds another one, or holds it as suspended or disabled |
| `access-token-policy`, `session-policy` | ended | One limit of the backup is less strict than the live limit |

The IP allowlists have their own counts, because each direction matters:

| Scope | Compared in | Counts |
| --- | --- | --- |
| `installation` | Each restore | 0 or 1 in each direction |
| `namespace` | Each restore | The namespaces that both sides hold |
| `access-token` | Only a restore that replaces the access tables | The tokens that both sides hold |

`liveAllowsMore` counts the lists where the live side allows an address that the backup does not. `backupAllowsMore` counts the reverse. One list can count in both. The comparison uses the address ranges, not the text: `10.0.0.0/8` is equal to `10.0.0.0/9` with `10.128.0.0/9`. A namespace or a token with no list, or with an empty list, allows each address. An installation with the switch off allows each address in each scope.

Skip access-table kinds when the restore keeps those tables. Retain the comparisons of collection IDs and IP ranges. Report the counts required by ADR 461 even when preservation prevents a change. Keep restricted repair details separate from the aggregate comparison.

A changed record counts as ended, because the database cannot tell a wider change from a narrower one. The guide says so.

### Points that this text settles

1. **A restore into an empty installation.** No live record exists, so nothing can be compared. The answer says `no-live-data` and gives no kind and no zero. The rule for "empty" is the one of #6194: the installation holds no namespace, and no earlier restore replaced its data.
2. **Memory.** Both stores hold the staged data in tables, so one read compares the tables and gives two numbers for each kind. The exception is the IP allowlists. The database selects the pairs whose text differs. The server reads one pair at a time, and does not read a value above the length that a list can have.
3. **A change between the check and the swap.** The swap counts again in its own transaction, when no other write can change the live data. The answer then holds only the counts of the swap, and `comparison.takenAt` says `swap`. The two counts can differ, and that is correct.
4. **A failed read.** The findings never stop a restore. A read that fails is an error of the database, and it fails the step as each other read of the step does. The server does not go on with a comparison that is missing.
5. **IP allowlists.** Under ADR 461 decision 13, keep the live switch and lists. A token held on both sides keeps its live list when replacing access tables.
6. **Range comparison.** Compare both directions. A disjoint backup list cannot by itself lock out an operator. Check the effective installation list after the start option applies.
7. **The option `--ip-allowlists` during the restore.** When the server runs with `--ip-allowlists=false`, the lists do not apply, so there is no warning. With `--ip-allowlists=true`, the switch is on, whatever the backup holds.
8. **The address of the caller.** It is the client address that the IP allowlist checks, never a forwarded header from a peer that is not trusted. An unknown address counts as outside each list, as the allowlist treats it. A later request can come from another address, so the text names "the address of this request".

Out of scope:

- To keep an end or a stop. ADR 461 decides this.
- To stop a restore, or to ask for a confirmation.
- The names or IDs of the records. The answer has counts and kinds only.
- The addresses of a list. The answer says in which direction the lists differ, and not which addresses. A holder of `server:restore` does not always hold the permission that shows them. The text of the command and the restore guide name the permission:

  | List | Shows the addresses | Changes the list |
  | --- | --- | --- |
  | Installation | `server:read-settings` | `server:manage-settings` |
  | Namespace | `namespace:read-settings` and `namespace:manage-ip-allowlist` | `namespace:manage-settings` and `namespace:manage-ip-allowlist` |

- The sponsor of an agent, and one output of a sharing rule that somebody took out. No route can end them today.
- A stricter value of another setting (#5669), jobs (#6099), and records with little harm, for example a retired blueprint.

## ADR check

| ADR | Decision that applies | Owner-tagged | Current rule | Result |
| --- | --- | --- | --- | --- |
| 38 | 3: "A check-only request runs the same checks and applies nothing." 9: "Each restore has a row with its state" | No | ADR 38 with ADR 42, 48, 70, 151, 210, 212 and 248 | No conflict. The check gets one more read and applies nothing |
| 212 | 5: "A restore writes three audit entries." | No | See the index. ADR 212 extends ADR 38 decision 9 | No conflict. The three entries stay. This change adds one, as the entries of the runners do |
| 398 | 3: "The API refuses a write that locks out the caller (owner, 2026-12-05). The API refuses such a write. In the result, the switch is on and the effective installation list does not hold the address of the caller." 5: "Deny-all stays as a second layer" | Yes | This ADR | See the note below |
| 403 | 1: "Any deny wins". 3: "Break-glass accounts obey the installation list" | Yes | This ADR | No conflict. The warning uses the same rule: a list that does not decode and an unknown address are a deny |
| 219 | 1: "A lock can set a switch to off (owner)." | Yes, in the title | With ADR 398 | No conflict. The warning names the lock |
| 17 | Every feature has a REST API | No | With ADR 30, 210, 222, 224, 266, 305 and 326 | No conflict. The CLI and the console read the same answer |
| 250 | Defense in depth | No | With ADR 382 and 396 | The design lists the layers |
| 461 | Accepted 2026-12-31 | Yes | Decisions 13–15 | Count differences at check and swap. Keep live lists and stops. Report quarantined memberships separately |

The comparison does not override the write guard of ADR 398 decision 3. It reads the effective list without changing it.

## Open questions

none

The questions that this text considered, with their answers: the empty installation (point 1), memory (2), the moment of the count (3), a failed read (4), the IP allowlist before and after ADR 461 (5 and 6), the start option (7), the address of the caller (8), and whether a finding stops the restore (no, the project manager decided it).

## Usability

- The operator sees the counts before the data changes only with `--check-only`, or in the first lines of a running restore. The restore does not wait.
- A count does not name the record. The guide gives the list to compare for each kind. The console can link to that list.
- The check does not show the addresses of the backup list. The operator reads the live list with `GET /api/dustpan/v1/settings`, and must know the old list to see the difference.
- A kind with two zeros is in the answer, so a reader can tell "compared and equal" from "not compared". The command prints only the kinds with a count above zero.
