## Why

**Persona: namespace administrator.** The administrator reads in the audit log who wrote state past a gate in error, and why. Today one refused write can give any number of passes, also weeks later. So one old refusal, with one old reason to look at, can open many writes. One refusal must stand for one exception.

The user path this change must make work:

1. **CLI.** A gate in error refuses the write of a person. The answer names the decision record.
2. **API.** The person asks for a pass with `POST /api/dustpan/v1/namespaces/{namespace}/decision-records/{id}/break-glass` and gets one.
3. **API.** The person asks again with the same record. The server answers 409 `gate.pass-issued` and says to try the write again.
4. **CLI.** The person tries the write again. The gate refuses it with a new decision record, and this record gives a new pass.
5. **Docs page.** `docs/guides/gate-break-glass.md` says both limits and what to do.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| 409 `gate.pass-issued` | This refused write already has a break-glass pass. Try the write again, and use the decision record of the new refusal. | `tofu apply` |
| 409 `gate.record-too-old` | This refused write is not of the last 24 hours. Try the write again, and use the decision record of the new refusal. | `tofu apply` |

## What Changes

- A decision record gives one break-glass pass at most. A pass that is used or expired counts too.
- A decision record of a refusal of more than 24 hours ago gives no pass.
- A decision record with a time more than 5 minutes in the future gives no pass.
- The store checks both limits in the transaction that makes the pass.

Out of scope: a pass that is bound to the content of the refused state.

## Usability

- Both errors say the next step, and the step is the same command that the person already ran.
- A person whose answer with the pass got lost tries the write again, and gets a new record.

## What main already does

- The store writes the pass and its audit entry in one transaction. (`internal/store/gatestore/breakglass.go`)
- Each state write that a gate in error refuses has a decision record of its own. A request on a locked workspace asks no gate and makes no record.

## ADR check

- **ADR 224 decision 13 (owner-tagged).** "for one change, at one evaluation". One pass for each refusal is a narrower reading. No conflict.
- **ADR 230 decisions 2, 3 and 5 (owner-tagged).** The actions, the fresh sign-in and the audit entries stay as they are. No conflict.
- **ADR 250 (owner-tagged).** The service and the store each check the age. The store decides the one pass with a unique index. No conflict.
- **ADR 322.** The change edits the baseline of each dialect in place. No conflict.

## Open questions

none
