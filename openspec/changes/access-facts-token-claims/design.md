## Context

The access limits read facts of the principal and the unit. ADR 369 decision 2 adds the verified claims of the job: the ref, the protected flag and the event source. The job record holds them after job-record-token-claims. The engine knows one schema minor for all subjects.

## Decisions

1. **Three flat fields in the access facts.** `ref`, `refProtected` and `eventSource` sit at the top of the context, next to `authAgeSeconds`. Reason: a limit reads `context.refProtected` with no nested record, and the access context has no group that would hold them.
2. **The claim carries the values, the service copies them.** The job claim holds the three values. The service copies them into the facts only when the credential is a job token. A subject with no job gets the zero value.
3. **The zero value is the safe value.** An empty ref, `false` and an empty source. A limit written as "forbid unless refProtected" refuses a subject with no job. No code rule adds an exception.
4. **The access schema is 1.1 and the engine knows one minor for each subject.** A small function returns the known minor of a subject: 1 for `access`, 0 for each decision point. The cache uses it. A schema at another minor fails closed. No compatibility code for 1.0.
5. **No second source in the gate package.** The gate reads the job record through the existing subject source. The gate package does not read the job store.

## Structure

The function `knownMinorOf(subject)` in the engine package replaces the constant `knownMinor`, so the next new field of one subject does not touch the other subjects. The facts builder takes the claim and the credential in one helper, so the copy is in one place.

## Risks

- A person writes a limit on `context.refProtected` and locks out every session. The docs page gives the example with the credential test and the decision record shows the facts.
- A stored limit of an installation that tests no new field keeps working: the new fields are extra context only.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| adapter | The engine accepts the access schema only at 1.1 and each decision point only at 1.0, and the Cedar context types the three fields. | Send access 1.0, access 1.2, a fact schema at 1.1 and a request with a string in `refProtected` straight to the engine and expect refusal. |
| service | The service copies the claim into the facts only for a job token and uses the zero value otherwise. | Give a subject with a claim and the credential `session` and expect the zero facts. Give a subject with no job and a limit on `refProtected` and expect a refusal. |
| subject source | The source builds the claim from the job record and fails closed for a job that does not resolve. | Give a job with a protected ref, an unprotected ref and an empty ref and read each claim. Give a missing job and expect `ErrDenied`. |
| handler | The handler refuses a write that the limit refuses, with the code gate.limited and a decision record. | Send a write with a job token of an unprotected ref through the route and expect 403 and no state change. |

## Contract

Access facts (JSON, schema `access/1.1`), new fields:

| Field | Type | Value |
| --- | --- | --- |
| `ref` | text | The ref of the job. Empty when the call has no job. |
| `refProtected` | boolean | The flag that the job record fixed at start. `false` when the call has no job. |
| `eventSource` | text | One of `api`, `agent`, `self-service`, `forge`, `schedule`, `trigger`. Empty when the call has no job. |

Job claim: `gate.JobClaim` gets the fields `Ref string`, `RefProtected bool` and `EventSource string`.

Engine: `knownMinorOf(subject)` returns 1 for the subject `access` and 0 for each decision point. A schema with another major or minor returns `gate.ErrInvalid`.

Errors: no new error code. A refusal by a limit keeps the code `gate.limited`.
