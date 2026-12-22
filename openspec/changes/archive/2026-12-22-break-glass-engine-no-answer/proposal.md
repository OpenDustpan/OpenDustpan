## Why

**Persona: site administrator.** When the policy engine is down, each gate in enforce mode refuses each state write. A pass lets a write through a gate with a broken text, but not in this case. So the pass does not help in the outage where a person needs it most. ADR 224 decision 13 already says that a pass covers both.

The user path this change must make work:

1. **API.** The engine does not answer, and the server refuses the write with `gate.unavailable`. The person asks for a pass with the decision record of the refusal, as for a gate with a broken text.
2. **CLI.** The person sends the pass with the next write, which goes through one time.
3. **API.** The decision record and the audit entries name each gate that nobody evaluated.
4. **Docs page.** `docs/guides/gate-break-glass.md` says how to use a pass when the engine does not answer.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The engine stopped after the issue of a pass for a gate with a broken text. | The write is refused, and the message says to ask for a new pass. | `POST /api/dustpan/v1/namespaces/{namespace}/decision-records/{id}/break-glass` |
| The answer of the engine is not trusted. | The issue answers 409 `gate.not-in-error`. | `GET /api/dustpan/v1/namespaces/{namespace}/decision-records/{id}` |

## What Changes

- A refusal because the engine did not answer sets `onlyGateErrors`, when no deny, approval or missing state fact also stops the write.
- The result of a gate gets the field `unanswered`. The warnings and the audit entries of the issue and the use name each such gate.
- A pass gets the mark `unansweredGates`. Only the issue for a write with an unanswered gate sets it.

Out of scope: a pass for an answer of the engine that the server does not trust.

## Usability

- The person uses the same two steps as for a gate with a broken text.
- The person sees which gates nobody evaluated before they ask for the pass.

## What main already does

- The engine port separates no answer from an answer that is not trusted. (`pkg/gate/gate.go`, `ErrNoAnswer`)
- The pass, its store, its route and its header come from the change `break-glass-pass-wiring`.

## ADR check

- **ADR 224 decision 13 (owner-tagged).** "A person can pass the gates whose result is `error` or `gate.ErrUnavailable` for one change, at one evaluation". The change builds the second half. No conflict.
- **ADR 230 decisions 2, 3 and 5 (owner-tagged).** The actions, the fresh sign-in and the audit entries stay as they are. No conflict.
- **ADR 250 (owner-tagged).** The issue and the use each check the mark. An answer that is not trusted fails closed. No conflict.

## Open questions

none
