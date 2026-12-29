## Context

A gate that nobody evaluated might deny the write. The server cannot know it, so the person decides, and the record says so.

## Decisions

1. **No answer is a gate in error.** The evaluation uses `ErrNoAnswer` for it. Every other fault of the engine stays `ErrUnavailable` and takes no pass, because an answer that does not authenticate can be an attack.
2. **A gate with an answer keeps it.** A deny, an approval and a missing state fact refuse the write with each pass.
3. **The pass carries a mark.** A person who got a pass for one gate with a broken text did not accept that every gate is unknown. When the engine stops before the use, that pass is refused and stays unused.

## Structure

The mark is an unexported field of the pass. Only `WithUnansweredGates` sets it, and the issue calls it from the stored record.

## Risks

- A person who holds `namespace:break-gate-error` can write during an outage past a gate that would deny. The action is in no built-in role, a final gate of the installation needs `installation:break-gate-error`, and the pass works one time.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| issue | The record must have `onlyGateErrors`. | A record with a deny or an answer that is not trusted gives 409. |
| decision | `onlyErrors` is false for a fault of the engine. | A fault next to no answer takes no pass. |
| kind of the refusal | Only a rule failure or no answer passes. | An `ErrUnavailable` with `onlyErrors` set uses no pass. |
| use | The store transaction checks the mark. | A pass with no mark is refused and stays unused. |

## Threat model

| Boundary | STRIDE | Threat | Guard | Hostile test |
| --- | --- | --- | --- | --- |
| engine | T | A false engine sends a bad answer so that a pass opens each gate. | A fault takes no pass. | An answer that is not trusted refuses the write with a pass. |
| HTTP route | E | A person stops the engine and uses an old pass for one broken gate. | The mark of the pass. | A pass with no mark is refused. |
| record | R | Nobody can tell which gates were not evaluated. | `unanswered` and the audit entry. | The record of the write names the gate. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Use of the pass | The engine answers again and a gate denies. | None. | No state is written. The pass stays unused. |
