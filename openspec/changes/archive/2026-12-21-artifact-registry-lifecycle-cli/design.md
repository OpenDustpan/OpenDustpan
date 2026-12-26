## Context

Release life cycle and reads sit on the stored registry release. Earlier parts added publish, signature checks, and grants. This part adds state moves and reads. ADR 419 extends ADR 345 decision 1. Its four decisions apply to all three kinds of release.

## Decisions

1. **Life cycle as one state type.** The stored release holds one state field. Deprecate, yank and revoke move it. A move out of revoked is refused.
2. **API moves, CLI reads.** Deprecate, yank and revoke run through the management API with the manage grant and a reason field. List, show, and keys list use the read grant. The CLI wraps the same API operations.

## Structure

Validate each move in the same transaction as the audit entry. A repeat in the target state succeeds without a write. Yank means retracted.

## Risks

- A client caches the index and asks for a yanked version. Download of a yanked version still succeeds.
- A revoked pin stops working. The 409 error names the version only.

## Diagrams

After this change:

```mermaid
sequenceDiagram
participant A as Namespace administrator
participant M as management API
participant S as store
A->>M: deprecate, yank or revoke with reason
M->>S: move state and write audit entry
```

States and transitions after this change:

```mermaid
stateDiagram-v2
published --> deprecated
published --> retracted: plugin only
deprecated --> retracted: plugin only
deprecated --> revoked
published --> revoked
retracted --> revoked
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| correctness | 100 | percent success | download of a yanked plugin version |
| correctness | 100 | percent refused with 422 | yank of a provider or a module version |
| correctness | 100 | percent refused with 409 | download of a revoked version |

## Threat model

Data flow and trust boundaries:

```mermaid
Namespace administrator -> management API -> registry store and audit log; Tool -> mirror, module index, plugin download
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Management API to registry store | T | A caller without the grant changes or reads a release. | authorize at point of use | Check the manage grant for yank and revoke and the read grant for reads, on the same namespace. | Call each route without the grant and across namespaces; each fails with 403 or 404. |
| Management API to registry store | T | A caller without the grant changes or reads a release. | boundary check | Validate the reason length and the state move before the store write. | Send a reason over 500 characters and a move out of revoked; both are refused. |
| Tool download to registry store | T | A tool fetches a revoked version through a cached index or a direct URL. | fail closed | Refuse revoked downloads with 409 at the download path. | Request the archive of a revoked version by direct URL; the server refuses. |
| Tool download to registry store | T | A tool fetches a revoked version through a cached index or a direct URL. | encode or contain | Omit yanked and revoked versions from each index answer. | Resolve a version range after yank and revoke; both are absent. |

## Contracts

**registry release**

- Invariant: Each release belongs to one namespace.
- Invariant: A revoked release refuses download.
- Invariant: A yanked release stays downloadable.
- Invariant: A provider or a module release is never retracted. The HTTP handler, the service and the store each refuse the move with `registry.ErrYankUnsupported`.
- `yank`: pre: caller holds the manage grant; release is a plugin; release exists in the namespace; release is not revoked. Post: index omits the version; download succeeds.
- `revoke`: pre: caller holds the manage grant; release exists in the namespace; reason has at most 500 characters. Post: index omits the version; download answers 409.

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Deprecate, yank or revoke a release | Store write fails. | Retry the same call. | Release stays in the prior state with no audit entry. |
| List after a move | Index read races the move. | Read the index again. | Index omits the version once the move commits. |
| Download a revoked version | Download races the revoke. | Later downloads refuse with 409. | Release stays revoked and the audit entry records the move. |
