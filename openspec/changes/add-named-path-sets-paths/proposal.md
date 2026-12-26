---
version: 7
---

Issue: #904.

## Why

**Persona: namespace administrator.** A namespace administrator groups file paths into named sets so gates and ownership rules route network, docs and other areas to the right reviewers. Today each gate repeats raw glob text and a CLI write with no path list fails in an unclear way.

The user path this change must make work:

1. **API.** Save a path set for the namespace with PUT and If-Match, and read it back.
2. **API.** Push a change that edits one file of the network module and read the path facts.
3. **Docs page.** Follow the docs page to name sets and use touches and only in a gate.
4. **E2e.** Drive the new path set routes with a console session that has a fresh sign-in, read them with an access token, and check the facts.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Save of a path set with a bad ID, zero patterns, more than 64 patterns, or a reused wider scope ID fails. | The server answers 422 `gate.invalid` and names the bad ID or pattern. | `GET /api/dustpan/v1/namespaces/{namespace}/path-sets` |
| Save of a path set with a stale If-Match version fails. | The server answers 409 `gate.version-conflict`. Read the path set again and save with the new version. | `GET /api/dustpan/v1/namespaces/{namespace}/path-sets` |
| A CLI write with no path list evaluates with missing path facts and a built-in template refuses. | The server names the gate that refused and says the path facts are missing. | `GET /api/dustpan/v1/namespaces/{namespace}/gates` |

Evidence for the claims above:

- Issue 904 asks for named path sets with server-computed paths.touches and paths.only facts and typed missing facts. Proof: Issue #904 scope: the path set object, its routes and audit entries; fact computation from the changed paths of a change order; typed missing when no path list exists.
- Issue 904 acceptance needs touches true for one file of the network module against modules/net/**, only true when every path matches, and fail closed on missing. Proof: Issue #904 acceptance criteria.
- ADR 226 holds the path set and fact rules. Proof: docs/adr/0226-facts-typed-versioned-fact-documents.md
- Gate routes exist on main for namespace, collection and unit scope; no path set routes appear in the pack. Proof: `gateObjectResources` in `internal/api/server/gate_objects.go` had no row for the path sets.

## What Changes

- New routes, added by this change: list, get-one, PUT with If-Match and DELETE for path sets, at /api/dustpan/v1/namespaces/{namespace}/path-sets and /api/dustpan/v1/namespaces/{namespace}/path-sets/{id}, with matching routes at installation, collection and unit scope. Each route declares its authorization action and writes audit entries.
- First PUT carries no If-Match and assigns version 1; an update with no If-Match gives 428; a stale version gives 409 `gate.version-conflict` (ADR 355 decision 2).
- When the installation setting `freshAuthEnabled` is on, a write needs a fresh authentication (ADR 230 decision 2, ADR 385 decisions 2 and 3), so an access token cannot write a path set. The setting is off by default, and an access token with the grant can then write one.
- The glob grammar has `*`, `?` and `**` as a whole segment. The server refuses the characters `\ [ ] { } !`, because they have different meanings in the glob dialects. A `?` matches such a character in a path, except the backslash: the server refuses a path that has one.
- Server computation of paths.touches and paths.only from the changed paths of a change order.
- Typed missing path facts with available false and fail-closed built-in templates.
- Add the path sets to `docs/reference/gate-config-api.md`.

Out of scope:

- Other fact groups beyond paths.touches and paths.only
- Ownership rule and gate authoring beyond reading path facts
- Pull request automation and comment rendering
- Decision record read route, owned by read-route-decision-records-change

Depends on:

- read-route-decision-records-change
- evaluate-gates-on-pulumi-jobs, for the evaluation at `change.planned` that gives the changed paths to `computePathFacts` (task 4.3)

Builds on (not a change):

- #899

## Usability

Where the path still costs the person time or surprises them:

- Pattern dialect surprises remain until the docs page shows tested glob samples.
- Missing path facts confuse CLI users unless the refusal names the gate.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The type `gate.PathSet`, the port `gate.Store.PathSets` and both SQL adapters exist, with the shadow rule, the limit of 64 path sets for each scope, the check of the readers at a delete and the reason for a set that a final gate reads. (`pkg/gate/gatetest/run_rules.go`, the cases `path-set-*`)
- The store did not check the globs, and no service method or route used the port.
- Gate denied error code exists. (`internal/errcode/catalog_gate.go:17`)
- Gate invalid error code exists. (`internal/errcode/catalog_gate.go:22`)
- A state write test covers gate checks for a job token. (`pkg/gate/statewrite_test.go:804`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 226: Facts: typed, versioned fact documents** (owner-tagged: decision 3, 13).

- Decisions that apply: 3 (extended), 13 (extended), 14 (current).
- Changed by: ADR 240 changes decision 4; ADR 241 extends decision 4; ADR 258 extends decision 7; ADR 263 changes decision 7; ADR 286 changes; ADR 342 extends decision 4; ADR 353 changes decisions 2 and 4; ADR 353 changes decision 10; ADR 353 extends decision 13; ADR 354 extends decisions 3 and 4. Chain to the end: ADR 240, ADR 241, ADR 258, ADR 263, ADR 286, ADR 342, ADR 353, ADR 354, ADR 297, ADR 248, ADR 313, ADR 343, ADR 358, ADR 366, ADR 365, ADR 301, ADR 333.
- Current rule: this ADR, with ADR 240, 241, 258, 263, 286, 342, 353, 354.
- Quote: "A path set is a stored object of a scope (the installation, a namespace, a collection or a unit) with an ID and 1 to 64 glob patterns."
- Quote: "A missing fact is a typed value (owner)."
- Quote: "A fact document holds at most 256 KiB."
- Effect: The change stores path sets and computes touches and only facts, returns typed missing values with fail-closed templates, and treats truncated paths as missing.
- Conflict: none.

**ADR 385: A fresh step is opt-in** (owner-tagged: decisions 1, 2, 3).

- Decisions that apply: 1, 2, 3.
- Changed by: ADR 431 changes decision 2 for the approval of a `destroy` only.
- Quote: "When the setting is off, the server asks a person for no fresh authentication."
- Effect: a write of a path set needs a fresh authentication only when `freshAuthEnabled` is on.
- Conflict: none.

**ADR 230 and ADR 355: Gate configuration routes, errors and audit entries** (ADR 355 accepted by the owner).

- Decisions that apply: ADR 230 decisions 2, 3, 4, 5 and 6; ADR 355 decisions 1 and 2.
- Quote: "A gate configuration error that wraps `gate.ErrConflict` has the status 409 and the code `gate.version-conflict`."
- Effect: The routes use the paths, the actions, the limits, the statuses and the codes of the other gate configuration objects. ADR 210 decision 10 lets a route require `If-Match`, so a replace with no header gives 428.
- Conflict: none. The first text of this change gave 400 and 412. The ADRs give 422 and 409.

**ADR 214: A user-facing feature needs its docs page in the same pull request** (not owner-tagged).

- Decisions that apply: 1 (current).
- Changed by: ADR 315 extends. Chain to the end: ADR 315.
- Current rule: this ADR, with ADR 315.
- Quote: "A pull request that adds or changes a feature that a person or a client can see adds or changes its page in the user documentation."
- Effect: The change ships a docs page in the same pull request.
- Conflict: none.

## Open questions

none

Each question below has a provisional answer by the PM decision rule (a benchmark, no persona upset or an escape hatch, not wrong after a step back). The owner reviews them on 14 Nov. No provisional answer changes the words of an owner decision.

1. Which glob dialect matches changed paths against path set patterns?
   - Options: Doublestar glob dialect with ** across separators; Gitignore dialect with anchored and negated patterns.
   - Provisional decision (owner review 14 Nov): Doublestar glob dialect with ** across separators.
   - Reason: The issue example modules/net/** needs ** to cross separators, and a plain dialect with no negation is easy to explain and test. Benchmark: Google Bazel BUILD globs use ** across directories with no negation, and document it.
   - Persona impact: A namespace administrator learns the dialect from tested samples on the docs page. Escape hatch: Both literal patterns of the issue match the same under either option, and the dialect is documented with tested samples.
   - Owner-tagged ADRs involved: ADR 226 (their words do not change).
2. What size caps refuse an oversize path set save and bound the changed path list?
   - Options: Pattern document at most 8 KiB and changed path list at most 4096 entries; Pattern document at most 4 KiB and changed path list at most 2048 entries.
   - Provisional decision (owner review 14 Nov): Pattern document at most 8 KiB and changed path list at most 4096 entries.
   - Reason: 64 patterns of 128 bytes fit in 8 KiB. A refusal that names the cap beats silent truncation. Benchmark: AWS documents explicit policy size quotas with a named error.
   - Persona impact: The administrator gets a clear refusal. Escape hatch: An oversize save stores nothing; shorten and save again.
   - Owner-tagged ADRs involved: ADR 226 (their words do not change).

Questions considered and answered:

- What is a path set and what happens with no path list or a large list? ADR 226 decision 13 defines the set, decision 3 gives typed missing facts that fail closed, decision 14 bounds the document at 256 KiB.
- Is a docs page needed? ADR 214 decision 1: yes, the routes and errors are user visible.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
