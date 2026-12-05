## Context

A principal lists namespaces from an address outside the allowlist of one namespace. The gated check refuses each object of that namespace, so the namespace list must leave it out. Main already does this through the left-out set of the scope. But the read of the namespaces with a list refuses at more than 1000 namespaces, and then the namespace list fails. The owner decided on 2026-12-05 (ADR 409 decision 5, open in PR #4764) that the excluded namespaces stay only on the namespace list, with no every-object read.

## Decisions

1. **Only the namespace list applies the exclusions.** GET /api/server/namespaces leaves out each namespace whose allowlist refuses the client address. No other list or read leaves out namespaces by the excluded names. The deleted-units read and the other lists refuse through the gated check. Caller access keeps its report of `all` with the excluded names (`pkg/access/caller_access.go:119`) until a later change removes `All`. Without the names, `all` would claim too much.
2. **The filter runs in SQL before the page.** Both dialects keep the filter in the query of the namespace list. The names go to the query as placeholders. The page and the cursor follow the filter.
3. **Paged read.** NamespacesWithList returns one page of at most 200 names (default 50), and the gate reads every page. No call refuses for size, so `ErrTooManyLists` goes away.
4. **Fail closed.** A failed page read, an invalid stored name or a list that does not decode fails the namespace list. The caller gets an error and no page.
5. **The candidate set stays.** The change does not remove `All` from `identity.Scope`. How the namespace list finds the namespaces of a principal with a grant on the installation is not decided (ADR 409, "Not decided here"). The list keeps the candidate set that main gives it.

## Structure

The gate keeps its left-out set. The handler of the namespace list is the only consumer that turns it into a filter.

## Risks

- A new list that reads the left-out set applies an exclusion that the owner did not allow. The design names the namespace list as the only consumer, and the review checks the call sites of `EveryObjectExcept`.
- An allowlist that changes between the gate read and the list query can show in that one request. The next request computes it again.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | The SQL filter of the namespace list leaves out the refused names, with placeholders | List with a refused namespace and a name with SQL text on sqlite and postgres |
| service | The gate reads each page and fails closed on a read error | Gate with a failing NamespacesWithList on the second page |
| HTTP handler | The namespace list from a refused address leaves out the namespace | Namespace list from a refused address, with and without a cursor |

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| Latency of a namespace list | 20 | percent added at most | list call with 1000 namespaces that have an allowlist |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart LR
 subgraph Client[Untrusted client]
 C[Request with access token]
 end
 subgraph Server[Server]
 H[Namespace list handler]
 G[IP allowlist gate]
 end
 subgraph Store[Store]
 S[(SQL store)]
 end
 C --> H
 H --> G
 G --> S
 H --> S
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Untrusted client to server | I | A client outside the allowlist learns the name of a namespace from the namespace list. | boundary check | The gate resolves the client address and checks it against each namespace allowlist | Request with a spoofed forwarded header from an untrusted peer is judged by the TCP peer |
| Untrusted client to server | I | A client outside the allowlist learns the name of a namespace from the namespace list. | encode or contain | The excluded names go to the store as placeholders | Namespace name with SQL text in the excluded names on sqlite and postgres changes no other row |
| Untrusted client to server | I | A client outside the allowlist learns the name of a namespace from the namespace list. | limit | Paged read of at most 200 names for each page | Store rows at 200 names and one past it; the namespace list still leaves out each refused namespace |
| Untrusted client to server | I | A client outside the allowlist learns the name of a namespace from the namespace list. | authorize at point of use | The handler applies the excluded names in the query of the page | Namespace list from a refused address leaves out the namespace on each page |
| Untrusted client to server | I | A client outside the allowlist learns the name of a namespace from the namespace list. | fail closed | A failed page read denies the namespace list | Gate with a failing NamespacesWithList on the second page gives an error and no page |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Gate read | A page of NamespacesWithList fails | Retry the request | The namespace list fails closed |

## Change impact (computed from main)

Tests:

- `internal/api/server/namespaces_list_test.go` tests the namespace list
- `pkg/ipallow/gate_list_test.go` tests the gate of the lists
- `internal/store/sqlite/ipallow_test.go` and `internal/store/postgres/ipallow_test.go` test NamespacesWithList

Docs pages:

- `docs/guides/access-review.md:200` names `identity.Scope`
