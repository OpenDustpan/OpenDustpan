---
version: 1
---

Issue: @@ISSUE@@. It depends on #6194, which gives the result of a restore the counts for the runners.

## Why

**Persona: operator.** An operator restores a backup into the same installation. After the backup, people took accesses away and set stops: they deleted a sharing rule, disabled a trigger, revoked a release, froze a namespace. The restore takes most of these records from the backup. So the accesses are back and the stops are gone, and nobody gets a message. The operator learns it from an incident, or not at all.

This change tells the operator, before the data is replaced and after it. It changes no record. Whether a restore keeps such a record is the question of ADR 461 (#5889, status proposed), and this change does not wait for the answer.

The user path:

1. **Check.** The operator runs `opendustpan restore --backup <id> --check-only`. The answer lists each kind of record that the restore would replace, with two counts: how many records ended since the backup and would work again, and how many stops somebody set since the backup and would be gone.
2. **IP allowlist.** The check also says when the IP allowlist after the restore would shut the operator out. It names the start option `--ip-allowlists=false`. So the operator learns it before the restore, not after it.
3. **Restore.** The operator runs the same command without `--check-only`. The command prints the same lines when the check of the server is complete. The restore does not stop for them.
4. **Result.** The answer of the ended restore holds the counts again, from the transaction that replaced the data. One audit entry holds them.
5. **Console.** `GET /api/dustpan/v1/restores/{id}` holds the same data for the console.
6. **Docs page.** `docs/guides/backup-restore-upgrade.md` says what each count means and which list to compare.

What the person may see, and the one command that helps:

| Case | What the answer says | The command that helps |
| --- | --- | --- |
| Records that ended since the backup work again | The warning `restored-ended-records`, with the counts in `comparison` | `opendustpan restore --backup <id> --check-only`, before the restore |
| Stops set since the backup are gone | The warning `restored-without-stops`, with the counts in `comparison` | The same |
| The two IP allowlists have no address in common | The warning `ip-allowlist-no-common-address` | Start the server with `--ip-allowlists=false` |
| The IP allowlist after the restore does not hold the address of the caller | The warning `ip-allowlist-excludes-caller` | The same |
| The IP allowlist after the restore is on and empty, or does not decode | The warning `ip-allowlist-excludes-everyone` | The same |
| The installation never held a namespace | `comparison.state` is `no-live-data`, and there is no count | `GET /api/dustpan/v1/restores/{id}` |

Evidence:

- Four end-to-end cases on SQLite and PostgreSQL show the harm of today: a deleted sharing rule, a disabled and a deleted trigger, a revoked release, and a workspace that left its collection. Each works again after a restore. They are in the local commit 8278ecc107effe8d187d9f218f478333efc45fad. #6270 and #6271 list the other records, which come from reading the code.
- The answer of a restore has no field for these records. Proof: `rg -n 'json:"' internal/api/server/restores.go` shows `preBackupFound`, `notHeld`, `runners` and `devData`, and none that compares other records.
- The start option exists and turns the lists off. Proof: `docs/guides/ip-allowlists.md`, "Lock-out recovery": "restart the server with `--ip-allowlists=false`". `pkg/dustpan/ipallow.go` (func checker) allows each address when the switch is off, and `pkg/dustpan/settings_resource.go` gives the option to the settings service as the static value of the switch.
- An empty list denies each address. Proof: `pkg/dustpan/ipallow.go` (func installationChecker), "An empty list denies every request too."

## What Changes

- A NEW package `internal/store/restorecompare`. It holds the list of the kinds and builds one read for both SQL stores. The read counts in the database, so no row of the backup or of the live data comes into the memory of the server.
- A NEW field `Comparison` of `backup.DevStripReport`, next to `Runners`. The check step sets it from the staged data. The swap sets it again in its transaction, at the end, after each step that keeps a live end. The value of the swap replaces the value of the check.
- A NEW field `comparison` in the answer of `GET /api/dustpan/v1/restores/{id}`.
- NEW warning codes, in the list of `backup.RestoreWarningCode`: `restored-ended-records`, `restored-without-stops`, `ip-allowlist-no-common-address`, `ip-allowlist-excludes-caller` and `ip-allowlist-excludes-everyone`.
- One NEW audit entry `restore:compare-with-live-data` in `@server` for each restore that replaced the data. It holds the state and the two counts of each kind that has one above zero.
- The input of a restore holds the client address of the caller, as the IP allowlist sees it. The check needs it.
- `opendustpan restore` prints the lines after the check and after the restore.
- The restore guide has a section for the counts and the IP allowlist.

### Kinds

"Ended" counts the records that work in the restored data, and that the live data does not hold or holds as ended or changed. "Set" counts the stops that the live data holds, and that the restored data does not hold or holds changed.

Each restore compares these kinds:

| Kind | Count | A record counts when |
| --- | --- | --- |
| `agent-egress-allowlist` | ended | The backup allows a host or an address range that the live data does not |
| `proxy-rules` | ended | The rules of a namespace, a stack or a workspace differ, or the live data has none |
| `collection-members` | ended | A stack or workspace is in another collection, or in none |
| `ip-allowlists` | ended | A list of the installation or of a namespace differs, or the switch is on only in the live data |
| `output-sharing-rules` | ended | The live data does not hold the rule, or one of its outputs |
| `triggers` | ended | The backup has it enabled, and the live data has it disabled or not at all |
| `registry-releases` | ended | The backup has it published, and the live data has it retracted, revoked or not at all |
| `registry-keys` | ended | The live data does not hold the key |
| `notification-sinks` | ended | The live data does not hold it, or holds it with another address |
| `notification-subscriptions` | ended | The backup has it active, and the live data has it suspended or not at all |
| `git-host-connections` | ended | The live data does not hold it |
| `freezes` | set | The freeze did not end, and the restored data does not hold it |
| `manual-locks` | set | The restored data does not hold the lock |
| `gates` | set | The restored data does not hold the gate or the approval rule, or holds another version |

Only a restore that replaces the access tables compares these kinds too:

| Kind | Count | A record counts when |
| --- | --- | --- |
| `access-tokens`, `principals`, `temporary-administrators`, `sign-in-providers` | ended | The backup has it active, and the live data has it ended, disabled or not at all |
| `grants`, `group-members` | ended | The backup has it active, and the live data has it ended or not at all |
| `trust-rules`, `agent-sponsors`, `git-host-installations`, `git-host-account-links` | ended | The live data does not hold it, or holds it for another namespace or principal |
| `passwords`, `passkeys`, `totp-factors` | ended | The live data does not hold it, holds another one, or holds it as suspended or disabled |
| `access-token-policy`, `session-policy` | ended | One limit of the backup is less strict than the live limit |

A table that the restore keeps has no line. A kind that a step of the swap already ends again, for example runners and join tokens, has no line. It has its own counts. When a later change keeps the live end of a kind, that change removes the kind from this list and adds its own count.

A changed record counts as ended, because the database cannot tell a wider change from a narrower one. The guide says so.

### Points that this text settles

1. **A restore into an empty installation.** No live record exists, so nothing can be compared. The answer says `no-live-data` and gives no kind and no zero. The rule for "empty" is the one of #6194: the installation holds no namespace, and no earlier restore replaced its data.
2. **Memory.** Both stores hold the staged data in tables, so one read compares the tables and gives two numbers for each kind. The exception is the IP allowlist: the server reads at most two values, and refuses to read a value above the length that a list can have.
3. **A change between the check and the swap.** The swap counts again in its own transaction, when no other write can change the live data. The answer then holds only the counts of the swap, and `comparison.takenAt` says `swap`. The two counts can differ, and that is correct.
4. **A failed read.** The findings never stop a restore. A read that fails is an error of the database, and it fails the step as each other read of the step does. The server does not go on with a comparison that is missing.
5. **What the IP allowlist warning means today.** The restore takes the list and the switch of the backup. So the danger is a list of the backup that does not hold the address of the caller. When the two lists have no address in common, no address that can use the API now can use it after the restore.
6. **What it means after a yes to question 5 of ADR 461.** Then only an address that both lists allow is allowed, and a list that was on stays on. With no address in common, no address can use the API after the restore. One function gives the list and the switch after the restore, and the warnings read only its result. The change that builds the yes changes this function and the text of `ip-allowlist-no-common-address`.
7. **The option `--ip-allowlists` during the restore.** When the server runs with `--ip-allowlists=false`, the lists do not apply, so there is no warning. With `--ip-allowlists=true`, the switch is on, whatever the backup holds.
8. **The address of the caller.** It is the client address that the IP allowlist checks, never a forwarded header from a peer that is not trusted. An unknown address counts as outside each list, as the allowlist treats it. A later request can come from another address, so the text names "the address of this request".

Out of scope:

- To keep an end or a stop. ADR 461 decides this.
- To stop a restore, or to ask for a confirmation.
- The names or IDs of the records. The answer has counts and kinds only.
- The list of a token. It belongs to the token, and only a restore that replaces the access tables brings it back with the token.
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
| 461 | Proposed, not accepted | - | - | This change does not use its answer |

Note on ADR 398 decision 3: a restore is a request that can give the same result as the refused write. The ADR speaks about the settings: its examples in decision 2 are "a PATCH that turns the switch on, and a write that empties the list". The restore does not refuse today, and this change does not make it worse: it adds the warning. The project manager decided on 2026-12-26 that the comparison does not stop a restore.

## Open questions

none

The questions that this text considered, with their answers: the empty installation (point 1), memory (2), the moment of the count (3), a failed read (4), the IP allowlist before and after ADR 461 (5 and 6), the start option (7), the address of the caller (8), and whether a finding stops the restore (no, the project manager decided it).

## Usability

- The operator sees the counts before the data changes only with `--check-only`, or in the first lines of a running restore. The restore does not wait.
- A count does not name the record. The guide gives the list to compare for each kind. The console can link to that list.
- A kind with two zeros is in the answer, so a reader can tell "compared and equal" from "not compared". The command prints only the kinds with a count above zero.
