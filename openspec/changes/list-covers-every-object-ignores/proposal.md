---
version: 10
---

Issue: #698, #2964.

## Problem

The problem: a principal lists namespaces from an address outside the allowlist of one namespace. The list must leave out that namespace, because the gated check refuses each object of it. Main already leaves it out, but the read of the namespaces that have a list refuses at more than 1000 namespaces. Then the whole namespace list fails. The owner decided on 2026-12-05 that the excluded namespaces stay only on the namespace list, with no every-object read. This change keeps the exclusions on the namespace list, makes the read page, and adds the hostile tests.

## Evidence

- The gate puts each refused namespace in the left-out set of the scope. Proof: pkg/ipallow/gate.go:110 (func Gate.ListObjects)
- The gate reads the namespaces with a list and fails closed on an error. Proof: pkg/ipallow/gate.go:189 (func Gate.refusedNamespaces)
- The read refuses at more than 1000 namespaces. Proof: pkg/ipallow/ipallow.go:18:const MaxNamespacesWithList = 1000
- The namespace list builds its filter from the scope. Proof: internal/api/server/namespaces.go:439 (func Handler.visibleNamespaces)

## Fix boundary

- Only the namespace list (GET /api/server/namespaces) applies the excluded namespaces. No other list, read or scope consumer gets them.
- The filter runs in the SQL query of the namespace list, before the page, in both dialects. The names go to the query as placeholders.
- NamespacesWithList reads in pages of 50 by default and 200 at most. The gate reads each page, so no namespace list fails for the size of the installation.
- The gate fails closed on a read error: the namespace list answers an error and no page.

Out of scope:

- The removal of the every-object read `All` from `identity.Scope`. A later change does it.
- Caller access shows `all` with its excluded namespaces on main (`pkg/access/caller_access.go:119`). That answer goes away with `All` in the later change. An answer of `all` without the excluded names would claim too much, so this change keeps it.
- How the namespace list finds the namespaces of a principal with a grant on the installation, with no `All`. ADR 409 (open in PR #4764) lists it under "Not decided here". This change keeps the candidate set that main gives the namespace list.
- MFA, SCIM, mTLS and the other steps of the milestone
- New sign-in methods

## Check

- Add store tests of the paged read at 200 names and one past it, in `internal/store/sqlite/ipallow_test.go` and `internal/store/postgres/ipallow_test.go`. Check: `go test -timeout 60m ./internal/store/sqlite ./internal/store/postgres -run NamespacesWithList -count=1`
- Add the hostile handler test of the namespace list from a refused address, in the NEW file `internal/api/server/namespaces_list_refused_test.go`. Check: `go test ./internal/api/server -run TestNamespaceListFromRefusedAddress -count=1`
- Run the e2e step with an access token against GET /api/server/namespaces from a refused address, update the docs page, run the usability check. Check: `make check` with zero findings

Depends on:

- ip-allowlists
- move-caller-routes-api-server

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The gate leaves out each namespace whose list refuses the client address. (`pkg/ipallow/gate.go:110 (func Gate.ListObjects)`)
- The gate fails closed when the read of the lists fails. (`pkg/ipallow/gate.go:189 (func Gate.refusedNamespaces)`)
- The read returns at most 1000 namespaces and otherwise fails with `ErrTooManyLists`. (`internal/store/sqlite/ipallow.go:45 (func Store.NamespacesWithList)`, `internal/store/postgres/ipallow.go:43 (func Store.NamespacesWithList)`)
- The namespace list filters in SQL before the page. (`internal/store/sqlite/namespace_page.go:19 (func Store.PageNamespaces)`, `internal/store/postgres/namespace_page.go:20 (func Store.PageNamespaces)`)
- The namespace list builds its filter from the left-out set of the scope. (`internal/api/server/namespaces.go:439 (func Handler.visibleNamespaces)`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 361: A scope that covers every object names the namespaces that it leaves out** (owner-tagged: decision 1, 2, 3).

- Decisions that apply: 1 (changed), 2 (changed), 3 (changed).
- Changed by: ADR 409 changes decisions 1, 2 and 3 (open in PR #4764). Chain to the end: ADR 409.
- Current rule: ADR 409 (open in PR #4764) decision 5.
- Quote: "`identity.Scope` gets a list of excluded namespaces next to `All`."
- Quote: "The IP allowlist gate fills the list (owner, option A of #698)."
- Effect: The change keeps the gate fill of ADR 361, but only the namespace list applies the excluded namespaces, as ADR 409 decision 5 says.
- Conflict: none.

**ADR 409: The ref of a plan, one namespace for each view, ownership rule entries, server-made grants, upgrade offers and drafts** (open in PR #4764; owner-tagged: decision 5).

- Decisions that apply: 5 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "drop the every-object read (`All`). Exclusions stay only on the namespace list."
- Quote: "How the namespace list finds the namespaces of a principal with a grant on the installation, with no `All` (decision 5)."
- Effect: The change applies the excluded namespaces only on the namespace list. It does not decide the second quote, which is under "Not decided here". It keeps the candidate set of main.
- Conflict: none.

**ADR 408: Environment labels, one namespace for each view, group ownership and audit retention** (owner-tagged: decision 2).

- Decisions that apply: 2 (changed).
- Changed by: ADR 409 changes decision 2 (open in PR #4764). Chain to the end: ADR 409.
- Current rule: this ADR, with ADR 409.
- Quote: "No view reads more than one namespace (owner, 2026-12-05)."
- Effect: The namespace list reads only the names of namespaces, not the objects in them. The change adds no view that reads objects of more than one namespace.
- Conflict: none.

**ADR 55: Sign-in and provisioning methods in milestone 4** (not owner-tagged).

- Decisions that apply: 8 (current).
- Changed by: ADR 70 changes decisions 4, 9 and 11; ADR 285 changes decision 5; ADR 297 changes decision 9; ADR 301 extends decisions 6 and 7; ADR 301 extends decision 10; ADR 320 changes decisions 1 and 2; ADR 321 extends decision 1; ADR 321 extends decision 6; ADR 321 extends decision 7; ADR 321 extends decision 9. Chain to the end: ADR 70, ADR 285, ADR 297, ADR 301, ADR 320, ADR 321, ADR 142, ADR 210, ADR 216, ADR 222, ADR 227, ADR 245, ADR 306, ADR 332, ADR 354, ADR 369, ADR 312, ADR 333, ADR 149, ADR 247, ADR 286, ADR 273, ADR 335, ADR 351, ADR 339, ADR 295, ADR 370.
- Current rule: this ADR, with ADR 70, 285, 297, 301, 320, 321.
- Quote: "IP allowlists are off by default, and each scope opts in."
- Quote: "A scope that did not opt in has no list."
- Effect: With the feature off or no opt-in, the gate excludes nothing.
- Conflict: none.

**ADR 408: RFC answers of 2026-12-05** (owner, 2026-12-05). Another pull request writes this ADR now. It is not on main yet, so this check gives the decisions in short form and quotes no line.

- Decision that applies: Q4-2. No view reads more than one namespace, for any principal. The only exception is the existing remote-read path, which reads the outputs of another namespace through its own grant check.
- Effect: The every-object scope of this change is a read across namespaces. The namespace filter of both dialects and the deleted-units read scope apply it to one query over many namespaces.
- Conflict: yes, open. ADR 361 is owner-tagged and keeps the every-object scope. ADR 52 decision 8 quote: "A principal with the right grant on the installation sees and manages every namespace in one view." Q4-2 says no view reads more than one namespace. The owner must decide how ADR 361 and ADR 52 decision 8 change. This change waits for that decision.

## Open questions

1. Q4-2 against ADR 361 and ADR 52 decision 8. The owner answer of 2026-12-05 allows no view across namespaces. This change keeps an every-object scope and filters one query over many namespaces. Options: (a) drop the every-object read and make each list one namespace, with the exclusion list only on the namespace list; (b) keep the change as it is until the owner amends ADR 361 and ADR 52 decision 8; (c) close the change. Recommendation: (a), because it follows the owner answer and needs only an amendment of ADR 361. The change is not spec-ready until the owner decides.

Questions considered and answered:

- Exclusion list or explicit list? ADR 361 decisions 1 and 2 chose the exclusion list. ADR 409 decision 5 (owner, 2026-12-05, open in PR #4764) keeps the exclusions only on the namespace list.
- Which consumers apply it? Only the namespace list leaves out namespaces (ADR 409 decision 5). The deleted-units read and the other lists refuse through the gated check. Caller access keeps its report of `all` with the excluded names until `All` goes away.
- Does the change remove `All` from `identity.Scope`? No. A later change does it, after the owner decides how the namespace list finds the namespaces of a principal with a grant on the installation.
- What if the feature is off? ADR 55 decision 8: no list, no exclusion.
- Refuse or page a large read of namespaces with a list? Page it. The PM decided: list APIs of AWS and Google page and do not refuse. Page size 50 by default, 200 at most.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
