# 407. Namespace roles, a token policy, ephemeral units, previews, promotions and upgrade offers

Status: accepted · 2026-12-05. Records the decisions of the project owner of 5 December 2026 on RFC 19, RFC 20, RFC 43, RFC 55 and RFC 56

Changed by:

- ADR 409 changes decision 8: a namespace administrator can allow a direct push for the origin `rollout`.
- ADR 409 extends decision 3: a blueprint may carry an explicit `afterDestroy`.
- ADR 409 extends decision 5: an upgrade offer needs a runner pool.
- ADR 409 extends decision 9: an upgrade offer also needs `unit:edit-inputs` on each unit that it changes.
- ADR 412 extends decision 3: a review unit must have a value of `afterDestroy`, and its time to live is a safety net.
- ADR 413 changes decision 6: an apply on each push of a review unit in the mode `apply` is the only added automatic start.

Changes:

- Extends ADR 216 decision 6: a namespace administrator with `namespace:manage-roles` makes custom roles of the namespace in both homes.
- Extends ADR 54: a namespace can refuse static service tokens.
- Extends ADR 360 decision 2: `afterDestroy` has no default, the namespace maximum holds for everyone, and a time to live needs a runner.
- Changes ADR 267 decision 9: a preview rule can apply, only to the forks that it made.
- Changes ADR 110 decision 5: the delivery of a request of the origin `rollout` is a review request by default. Only the team that owns the target repository can allow a direct push.

## Context

Five RFCs had open questions that waited for the project owner:

- [RFC 19](../rfc/0019-users-teams-roles.md): "Which administrators can make custom roles, and can a custom role belong to one namespace?"
- [RFC 20](../rfc/0020-access-tokens.md): "Can an administrator turn off static service tokens for a namespace?" ADR 54 lists the same question under "Not decided here".
- [RFC 43](../rfc/0043-ephemeral-units.md): owner decisions D8, D9 and D11. They are the default of `afterDestroy`, a lifetime limit for administrators, and a lifetime limit for teams that use only the CLI.
- [RFC 55](../rfc/0055-environment-promotion.md): owner decision D10 (a preview rule applies), and the shape of a promotion.
- [RFC 56](../rfc/0056-upgrade-pull-requests.md): the "Proposal (2026-10-30)", decisions 1 to 11.

ADR 360 decision 2 (owner) says: "The time to live is a setting of a unit. A blueprint gives a default for it. A namespace gives a maximum for it." Its "Not decided here" leaves the administrators and the expiry open.

ADR 267 decision 9 says: "A trigger starts a plan and nothing else." It adds: "A later decision can allow it. It must keep the gate of decision 3".

ADR 110 decision 5 lets a request in the home `git` commit "as a review request or a direct push".

The project owner answered these questions on 5 December 2026. Three answers differ from the recommendation of the PM: Q43-1, Q43-3 and Q56-1.

No tag shipped these features, so the project needs no migration and no compatibility path (ADR 72).

## Decision

1. **Custom roles of a namespace, in both homes (owner, 2026-12-05).** Q19-1.
   - A namespace administrator with `namespace:manage-roles` makes custom roles of that namespace. This holds with `identity.principalHome: installation` and with `identity.principalHome: namespace`.
   - A custom role of a namespace holds only actions on objects inside that namespace. The server refuses a role that holds an action on the installation or on another namespace.
   - A custom role of the installation needs `installation:manage-roles`.
   - ADR 215 decision 9 still applies: a namespace role is used only in grants on that namespace and on objects inside it.
2. **A namespace can refuse static service tokens (owner, 2026-12-05).** Q20-2.
   - A namespace token-policy setting allows or refuses the create and the use of static service tokens in the namespace.
   - The default allows them.
   - A change of the setting needs `namespace:manage-token-policy` and writes an audit entry.
   - The API shows the effective value and its source.
   - The installation can also refuse them. A namespace value can only be stricter than the installation value (ADR 216).
3. **`afterDestroy` has no default (owner, 2026-12-05).** Q43-1. This differs from the recommendation of the PM. A unit that has a destroy time must have a value of `afterDestroy`: `keep` or `delete`. The server has no default for it. The server refuses a write that gives a unit a destroy time with no `afterDestroy`. The error names the missing field and the two values.
4. **The maximum time to live holds for everyone (owner, 2026-12-05).** Q43-2. The namespace maximum of ADR 360 decision 2 holds for each principal, administrators too. An administrator who needs a longer life raises the maximum. That change writes its own audit entry.
5. **A feature that needs the server to act needs a runner (owner, 2026-12-05).** Q43-3. This differs from the recommendation of the PM.
   - Ephemeral units are not available without a runner. The server refuses a destroy time on a unit with no runner that can destroy it.
   - The same rule holds in general: each feature that needs the server to act on a unit needs a runner.
   - Without a runner, the feature is unavailable. The API says why: it names the feature, the unit or the namespace, and the missing runner.
   - The destroy hold of RFC 43 decisions 6 and 6a does not apply. A unit with no destroy path gets no destroy time.
6. **A preview rule can apply to its own forks (owner, 2026-12-05).** Q55-1. This amends ADR 267 decision 9. The submit of a preview rule of RFC 55 can start an apply. It does so only on the forks that the rule made. Each gate and each approval rule of the fork applies, as for any change. No other automatic start applies.
7. **A promotion is an edit of the target (owner, 2026-12-05).** Q55-2.
   - A promotion commits an edit of the target. For a request in git, the edit is a write-back commit.
   - The edit starts a plan under the gates of the target.
   - When a gate refuses the plan, the answer is 201. The edit stays committed. The decision record says why the plan stopped.
8. **A `rollout` upgrade is a review request by default (owner, 2026-12-05).** Q56-1. This differs from the recommendation of the PM. It changes decision 3 of the RFC 56 proposal.
   - The delivery of an upgrade offer is configurable.
   - The default is a review request.
   - Only the team that owns the target repository can allow a direct push for that repository.
   - This changes ADR 110 decision 5 for the origin `rollout` only.
9. **The rest of RFC 56 (owner, 2026-12-05).** Q56-1. Decisions 1 to 11 of the "Proposal (2026-10-30)" of RFC 56 apply, with decision 3 as decision 8 of this ADR changes it:
   1. An offer starts only by a call.
   2. One upgrade revision for each request.
   3. The delivery of an offer (as decision 8 of this ADR changes it).
   4. OpenDustpan gates still apply.
   5. The review request: its branch, title and body.
   6. No duplicates.
   7. A newer offer replaces an older one.
   8. A closed offer is a refusal.
   9. Apply.
   10. Limits.
   11. Which requests pin which version: the filter `blueprintVersion`.

## Benchmarks

Designed against these, as a comparison only, never a compliance claim:

- GitLab makes custom roles at the top-level group. GitHub organization owners make custom repository roles for their organization only (decision 1).
- GitHub organizations can refuse classic personal access tokens. Google Cloud has the organization policy `iam.disableServiceAccountKeyCreation` (decision 2).
- HCP Terraform and Pulumi Cloud keep a workspace or a stack after a timed destroy by default. Spacelift deletes the stack. The owner chose an explicit value over each default (decision 3).
- AWS Service Control Policies also hold for the administrators of a member account (decision 4).
- Pulumi Cloud TTL stacks and review stacks need Pulumi Deployments to act (decisions 5 and 6).
- Argo CD and Flux promote through a commit to the target (decision 7).
- Renovate and Dependabot open a pull request, and the merge is the consent (decision 8).

## Consequences

- The PM finds each OpenSpec change and each doc that assumes a server action with no runner. The PM gates each one on a runner (decision 5). The PM updates the changes in a separate pull request.
- The error catalog gets a code for a feature that is unavailable with no runner. The API answer names the reason.
- The unit read shows `afterDestroy` with no default. The destroy-time write refuses a missing value.
- The audit log gets entries for a change of the namespace token policy and of the namespace maximum time to live.
- The words of RFC 55 owner decision D10, option 1, are now the rule of ADR 267 decision 9.

## Open conflicts

This is not amended here. The owner decides it:

- RFC 43 decision 6 gives "Any other unit, for example a unit that only a person's own CLI writes: no path. ... At its destroy time the unit goes on a destroy hold (decision 6a)." Decision 5 of this ADR gives such a unit no destroy time. RFC 43 decision 6 also gives a unit of a Catalog request in the home `git` a path where "the team's CI destroys". This ADR does not decide whether that path counts as a runner.

## Not decided here

- Whether a blueprint lifetime can give the value of `afterDestroy` to its units.
- Whether a namespace administrator can make a role with an action that the administrator does not hold (decision 1).
- How the server knows the team that owns a target repository (decision 8). ADR 408 decision 4 gives the ownership of units and groups.
- The list of features that decision 5 gates, beyond ephemeral units. The PM writes it from the check of the changes and the docs.
- Whether the gate of decision 5 checks for a runner pool of the unit, of the namespace or a runner that is online.
- The scope of the schedule gate of ADR 267 decision 15 for the starts of a preview rule.
- Whether the namespace token policy also refuses workload tokens of a kind other than static service tokens.

## Changelog

- 2026-12-05, amendment (ADR 409), with the owner's word of 2026-12-05:
  decision 8 says "Only the team that owns the target repository can
  allow a direct push for that repository." The words stay. For the origin
  `rollout`, a principal with `namespace:manage` on the namespace of the
  target unit can allow it. Read ADR 409 decision 10.
