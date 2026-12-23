## Context

Pulumi jobs run through the job service and the runner. CLI writes enter through the Pulumi Cloud-compatible adapter. Both call the same gate service with the facts of the moment.

## Decisions

1. **Job points in the job service.** Evaluate change.propose at job start, change.planned after the preview stores the plan, change.apply before dispatch of the update phase.
2. **CLI point in the Pulumi adapter.** Check state.write in the update create handler after the body decode and the authorization, and before the store create. The operation kind is `apply` for `/update`, `refresh` for `/refresh` and `destroy` for `/destroy`. A preview and a create with the option `dryRun` skip the check: the service and the store refuse each save of state of such an update. A kind that the handler does not know is refused. A deny returns the Pulumi shape with code and message.
3. **A job token meets state.write too.** The job model decides first. A write that it refuses runs no gate and has no record. After it allows the write, the gates of state.write run and the server writes a decision record (ADR 395). The start of an update with a job token meets the same check, with the stored kind and the stored option `dryRun`, because the start gives the lease that saves state and another principal can have created the update.
4. **Reuse of the OpenTofu slice.** Reuse the gate service and fact producers. Add only Pulumi call sites and fact values.

5. **Evaluation before the call site.** The evaluation of change.planned lives in `pkg/gate` and knows no tool. Its call from the job path is a pull request of its own.
6. **OpenTofu jobs first.** The server refuses to start a Pulumi job on a runner. So the job points reach OpenTofu jobs first, through the same call site.
7. **One engine request set for each unit.** Two units can hold different path sets, and a policy set has one schema. So the service asks the engine once for each unit.
8. **A failed producer gives a warning.** The result is then warn and not allow, so a change with facts that are not known does not apply by itself.
9. **Break-glass.** A break-glass at change.planned is refused in this change.

## Structure

Unexported evaluator type with a constructor that loads the compiled policy set, the fact schema version and the scope chain. Only the constructor makes a value, and it refuses an unknown decision point.

## Risks

- Double evaluation of change.apply and state.write for one runner update
- Stale facts between apply evaluation and phase dispatch

## Diagrams

After this change:

```mermaid
sequenceDiagram
participant C as Pulumi CLI
participant A as Pulumi adapter
participant G as gate service
C->>A: POST /update, /refresh or /destroy
A->>G: state.write
G-->>C: 403 on deny
```

States and transitions after this change:

```mermaid
stateDiagram-v2
[*] --> queued
queued --> running: propose allow
running --> awaitingApproval: new requirement
awaitingApproval --> running: approvals met
running --> refused: deny or error
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| gate evaluation overhead | 50 | ms p95 per evaluation | Pulumi update create and job phase dispatch |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
 C[Pulumi CLI] -->|POST update, refresh, destroy| A[Pulumi adapter]
 A --> G[gate service]
 J[job service] --> G
 G --> S[(records)]
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Pulumi CLI to Pulumi adapter | S | A caller forges facts to pass state.write | boundary check | Adapter builds facts from server state only | Send a forged fact document; adapter ignores it |
| Pulumi CLI to Pulumi adapter | S | A caller forges facts to pass state.write | encode or contain | Unit resolved by stable ID | Send a cross-unit name; adapter resolves only its own unit |
| Pulumi CLI to Pulumi adapter | S | A caller forges facts to pass state.write | limit | Body size cap | Send an oversize body; adapter refuses |
| Pulumi CLI to Pulumi adapter | S | A caller forges facts to pass state.write | authorize at point of use | Credential checked before the engine call | Send the job token of a plan phase to the create; the job model refuses it. Send the token of an apply phase under a deny gate; the gate refuses it. Start the update of a person with each token; the same check refuses it. Let the read of the update fail; the start gives no lease |
| Pulumi CLI to Pulumi adapter | E | A caller sends `dryRun` to skip state.write and then saves state | limit | The service and the store refuse each save of state of a dry run | Create a dry run and send a checkpoint, a delta, a journal batch and a complete; no state changes |
| Pulumi CLI to Pulumi adapter | S | A caller forges facts to pass state.write | fail closed | Deny answers 403 and writes an audit entry | Force a deny and check the 403 shape |

## Contracts

**gate evaluation**

- Invariant: Evaluate mode never stops a change
- Invariant: Engine error in enforce mode stops the change
- `State write at update create`: pre: the create is an update, a refresh or a destroy, and not a dry run. Post: Deny creates no update and answers 403.

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| state.write at Pulumi update create | Store create fails after allow | CLI retries; each attempt evaluates again with its own record | No update created and no duplicate on retry |
