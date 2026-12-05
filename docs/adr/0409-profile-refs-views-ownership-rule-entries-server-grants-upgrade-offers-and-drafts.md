# 409. The ref of a plan, one namespace for each view, ownership rule entries, server-made grants, upgrade offers and drafts

Status: accepted · 2026-12-05. Records the owner decisions of 5 December 2026 on N4, Q4-2, R1-1, RFC 141, server-made grants, RFC 56 and drafts

Changed by:

- ADR 410 extends decision 6: it decides the no-match result, the limit of 20 entries and the source kind table of "Not decided here".

Changes:

- Changes ADR 405 decision 1: under `none`, the ref decides for every source kind. An unprotected ref, or a start by hash or file set, opens no profile.
- Changes ADR 408 decision 2: the access-review export is a second named exception. Background work is not a view.
- Changes ADR 52 decision 8: the view of every namespace for site administrators is removed.
- Extends ADR 52 decision 10: an export across namespaces needs a grant on the installation, a fresh authentication and an audit entry.
- Changes ADR 361 decisions 1, 2 and 3: no every-object read `All`. The excluded namespaces stay only on the namespace list.
- Changes ADR 225 decision 9: `when` of an ownership rule is an ordered list of entries with `if` and `result`.
- Changes ADR 407 decision 8: a namespace administrator can allow a direct push for the origin `rollout`.
- Extends ADR 407 decision 3: a blueprint may carry an explicit `afterDestroy`.
- Extends ADR 407 decision 5: an upgrade offer needs a runner pool.
- Extends ADR 407 decision 9: an upgrade offer also needs `unit:edit-inputs` on each unit that it changes.
- Extends ADR 406 decision 11: the person who confirms a draft may also approve the change order.

## Context

The project owner answered ADRs 405 to 408 earlier on 5 December 2026. The answers left questions open. The lead relayed the owner's answers at about 20:20 UTC:

- N4. ADR 405 decision 1 says:

  ```text
  `none`, the default. A plan with the source kind `forge` of a branch that is not protected opens no profile.
  ```

  The question: must an API, a schedule or a follow plan of such a branch also open no profile?
- Q4-2, point 1. ADR 408 decision 2 says: "The one exception is the remote read of outputs". ADR 52 decisions 8 and 10 say:

  ```text
  A principal with the right grant on the installation sees and manages every namespace in one view.
  The export covers every grant.
  ```

  Both read more than one namespace.
- Q4-2, point 2. ADR 408 "Not decided here" lists:

  ```text
  Operator work across namespaces that is not a view, for example a backup, a restore, a migration or the retention deletion
  ```
- Q4-2, point 3. ADR 361 decision 1 (owner) says:

  ```text
  `identity.Scope` gets a list of excluded namespaces next to `All`.
  ```

  A scope with `All` reads across namespaces.
- R1-1 and RFC 141. The owner directed that `when` of an ownership rule becomes an ordered list. The model is GitLab CI `rules:` with `if:`. RFC 141 records that direction and asks three open questions. ADR 225 decision 9 (owner) says:

  ```text
  `when` is a Cedar condition over the facts of `change.planned`. It is type-checked at save with the same schema as the gates. Empty means true.
  ```
- QRG-1. The OpenSpec change `store-approved-reach-of-grant` stores the approved reach with each grant. Three paths write a grant with no cover proof. They are the first administrator, the temporary site administrator and the demo users. The question: which reach do they store?
- UO-2, UO-4 and UO-5. The OpenSpec change `upgrade-pull-requests` gets a redraft to the upgrade offers of RFC 56. The redraft has three questions. RFC 56 decision 1 says: "The call needs `blueprint:roll-out` on the blueprint." ADR 407 decisions 8 and 5 say:

  ```text
  Only the team that owns the target repository can allow a direct push for that repository.
  each feature that needs the server to act on a unit needs a runner.
  ```
- N3 of the Dusty changes. ADR 406 decision 11 says: "The confirm and the approval are two acts". The question: can the person who confirms a draft also approve the change order?
- QEU-1. ADR 407 "Not decided here" lists: "Whether a blueprint lifetime can give the value of `afterDestroy` to its units."

The answer to UO-4 differs from the recommendation of the lead. The lead recommended to refuse a direct push for the origin `rollout` for now.

No tag shipped these features, so the project needs no migration and no compatibility path (ADR 72).

## Decision

### Profile credentials of a plan (N4)

1. **The ref decides for every source kind (owner, 2026-12-05).** N4, option B. This amends ADR 405 decision 1. The owner's words: "The ref decides for every source kind. An unprotected ref, or a start by hash or file set, opens no profile under `none`."
   - With `reviewRequestPlans.profiles` set to `none`, a plan of a ref that is not protected opens no profile. This holds for each source kind, not only `forge`.
   - A plan that starts by a commit hash or by a file set opens no profile under `none` too.
   - The value `read`, the error and the change rules of the setting in ADR 405 decision 1 stay.

### One namespace for each view (Q4-2)

2. **The access-review export is a second named exception (owner, 2026-12-05).** Q4-2, point 1, option B. This amends ADR 408 decision 2 and extends ADR 52 decision 10. The owner's words: "The access-review export stays as a second named exception (installation grant only, fresh authentication, audit entry)."
   - The access-review export of ADR 52 decision 10 can read more than one namespace.
   - Such an export needs a grant on the installation, a fresh authentication and an audit entry.
   - The remote read of outputs stays the first exception of ADR 408 decision 2.
3. **No view of every namespace (owner, 2026-12-05).** Q4-2, point 1. This amends ADR 52 decision 8. The owner's words: `The cross-namespace view of ADR 52 d8 is removed.` A site administrator opens one view for each namespace, as ADR 408 decision 2 says.
4. **Background work is not a view (owner, 2026-12-05).** Q4-2, point 2, option A. The owner's words: "Background work (backup, restore, migration, retention) is not a view. Q4-2 does not apply." ADR 408 decision 2 does not apply to a backup, a restore, a migration or a retention deletion. These keep their current scope.
5. **No every-object read (owner, 2026-12-05).** Q4-2, point 3. This amends ADR 361 decisions 1, 2 and 3. The owner's words: "drop the every-object read (`All`). Exclusions stay only on the namespace list."
   - A scope has no every-object read `All`.
   - The list of excluded namespaces stays only on the namespace list.

### Ownership rules (R1-1 and RFC 141)

6. **`when` is an ordered list of entries (owner, 2026-12-05).** R1-1, RFC 141 option 1. This amends ADR 225 decision 9.
   - `when` of an ownership rule is an ordered list of entries. Each entry has an `if` and a `result`. The owner directed this shape before this ADR, and RFC 141 records it.
   - The semantics follow GitLab CI `rules:` with `if:`. The owner's direction: "use the existing `when`, with no `unless` field."
   - Each `if` keeps the Cedar schema and the type test at save of ADR 225 decision 9.
   - RFC 141 open question 1: the save refuses an entry with no `result`. The owner's words: "refuse an entry with no `result` at save."
   - RFC 141 open question 2. An evaluation error stops at that entry with the result `never`. The server records the error. It never goes to the next entry. The owner's words:

     ```text
     an evaluation error stops at that entry with `never` and is recorded; never the next entry.
     ```
7. **Who saves an `auto` entry (owner, 2026-12-05).** RFC 141 open question 3. The owner's words:

   ```text
   the existing action that manages the rule, plus a fresh authentication when the save adds or changes an `auto` entry; an audit entry names it.
   ```

   - A save of an ownership rule needs the action that manages the rule today.
   - A save that adds or changes an `auto` entry also needs a fresh authentication.
   - The audit entry of that save names the `auto` entry.

### Grants that the server makes (QRG-1)

8. **The server computes the reach from the role at the write (owner, 2026-12-05).** QRG-1, option (c). The owner's words: "Compute the reach from the role at the write, in the same transaction."
   - This holds for the grants that the server makes: the first administrator, the temporary site administrator and the demo users.
   - It holds also for the housekeeping grants (`grt-housekeeping-*`). The baselines seed them now, and a later change moves them to an install path. The owner's answer names "grants the server makes itself", so rule (c) covers them, at each write path.
   - The server computes the approved reach of such a grant from its role. It does so in the transaction that writes the grant.

### Upgrade offers (RFC 56)

9. **An offer also needs `unit:edit-inputs` (owner, 2026-12-05).** UO-2. This extends decision 1 of the RFC 56 proposal, which ADR 407 decision 9 applies. The owner's words: "`blueprint:roll-out` AND `unit:edit-inputs` on each unit that the offer changes."
   - The rollout call that starts an offer needs `blueprint:roll-out` on the blueprint.
   - It also needs `unit:edit-inputs` on each unit that the offer changes.
   - ADR 117 decision 2 is not amended. Its row of `unit:edit-inputs` already covers "an upgrade of its blueprint version".
10. **A namespace administrator can allow a direct push for `rollout` (owner, 2026-12-05).** UO-4. This differs from the recommendation of the lead. It amends ADR 407 decision 8. The owner's words:

    ```text
    a namespace administrator (namespace:manage on the target unit's namespace) may allow direct push for the origin `rollout`.
    ```

    - For the origin `rollout`, this ADR replaces the sentence of ADR 407 decision 8 about the team that owns the target repository.
    - A principal with `namespace:manage` on the namespace of the target unit can allow a direct push for the origin `rollout`.
    - A change of that setting needs a fresh authentication and writes an audit entry, as for the other security settings.
    - The default stays a review request.
11. **An upgrade offer needs a runner pool (owner, 2026-12-05).** UO-5. This extends ADR 407 decision 5. The owner's words:

    ```text
    Upgrade offers need a runner pool (a forge push is the server acting), as write-back.
    ```

    The gate of ADR 407 decision 5 applies to an upgrade offer.

### Drafts and ephemeral units

12. **The person who confirms a draft may also approve (owner, 2026-12-05).** N3 of the Dusty changes. This extends ADR 406 decision 11. The confirm and the approval stay two steps, and each step writes its own audit entry. The owner's words:

    ```text
    A person who confirms a Dusty draft may also approve the change order; confirm and approve are separate steps, each with its own audit entry.
    ```

13. **A blueprint may carry an explicit `afterDestroy` (owner, 2026-12-05).** QEU-1. This extends ADR 407 decision 3 and answers the first item of its "Not decided here". The owner's words: "the blueprint may carry an explicit `afterDestroy`." The server still has no default for `afterDestroy` (ADR 407 decision 3).

## Benchmarks

Designed against these, as a comparison only, never a compliance claim:

- GitLab CI/CD gives a protected variable only to a pipeline on a protected branch or tag. What started the pipeline does not matter (decision 1).
- GitHub asks for a new authentication (sudo mode) before a sensitive action, such as a change of a security setting (decisions 2, 7, 10).
- Backup tools such as `pg_dump` run as the database operator, not as a user of an application (decision 4).
- GitLab CI `rules:` evaluates its entries in order, and the first match wins. A matched `if` with no `when` gets `on_success` in GitLab. Decision 6 refuses such an entry, because that default could allow an automatic apply.
- Kubernetes RBAC compares a binding with the permissions of its role at the write. A binding cannot give more than the role holds (decision 8).
- Renovate and Dependabot need write access to each repository in which they open a change (decision 9).
- GitHub lets a repository administrator allow a bypass of a branch protection rule (decision 10).
- Dependabot runs its updates on GitHub Actions runners (decision 11).

## Consequences

- RFC 56 records the answers to UO-2, UO-4 and UO-5 in its Outcome section.
- The OpenSpec changes that these answers touch take them in separate pull requests of the PM:
  - `start-plan-on-push-review` and the setting of ADR 405 (decision 1).
  - The export and the views (decisions 2 to 5), and `list-covers-every-object-ignores` (decision 5).
  - `add-ownership-rules-conditional-auto` (decisions 6 and 7).
  - `store-approved-reach-of-grant` task 2.1b (decision 8).
  - `upgrade-pull-requests` (decisions 9 to 11).
  - The Dusty changes (decision 12) and `ephemeral-units` (decision 13).
- The test of the Dusty changes that skips the confirm and approve case becomes an explicit test (decision 12).
- The open conflict of ADR 408 with ADR 52 decision 8 is decided by decision 3. The other open conflicts of ADR 408 stay open.
- RFC 141 stays open for the items of its proposal that this ADR does not record.

## Not decided here

- The items of the RFC 141 proposal that the owner did not answer. Examples are the limit of 20 entries, the no-match result and the source kind table.
- Whether the confirm makes the person an author for `authorMayApprove` of ADR 225 decision 7 (decision 12).
- How the namespace list finds the namespaces of a principal with a grant on the installation, with no `All` (decision 5).
- Whether a blueprint value of `afterDestroy` is copied at create, and whether a request value replaces it (decision 13). The OpenSpec change `ephemeral-units` gives a proposal.
- ADR 407 decision 5 covers write-back. The scope of the pool (unit, namespace or online runner) stays open (decision 11).
