# 405. Profile credentials in review request plans, and review units in Milestone 5

Status: accepted · 2026-12-05. Records two decisions of the project owner of 5 December 2026 on RFC 27

Changed by:

- ADR 409 changes decision 1: under `none`, the ref decides for every source kind. An unprotected ref, or a start by hash or file set, opens no profile.
- ADR 412 extends decision 2: a review unit is an ephemeral unit with the origin "review request". Its definition comes from the source unit's code at the head SHA.
- ADR 465 changes decision 1: the value `read` does not open `login/opendustpan` for a plan of a branch that is not protected.

Changes:

- Extends ADR 213 decision 2: a plan of a review request on a branch that is not protected opens no profile by default. A namespace setting can allow the access `read`.

## Context

[RFC 27](../rfc/0027-pull-request-automation.md) keeps the owner decisions of its "Proposal for Milestone 5" open. This ADR records the answers to questions 10 and 14.

Question 10 asks which profile credentials a plan of a review request gets. RFC 5 opens each profile of a plan phase with the access `read`. The read role of a cloud is enough to copy data out. The code of a branch that is not protected runs in the plan. ADR 213 decision 2 keeps the secrets of a unit from a plan of such a branch. It does not name the credentials of a profile.

Question 14 asks when a temporary unit for each review request comes. The Pulumi Cloud name of this feature is review stacks. The PM recommended "after Milestone 5", with ephemeral units (RFC 43). RFC 55 proposes preview rules that make such units from a blueprint.

The owner answered on 5 December 2026. Question 10: the recommendation (c), with the default `none`. Question 14: the feature goes in Milestone 5. This is not the recommendation of the PM.

No tag shipped review request plans or review units, so the project needs no migration and no compatibility path (ADR 72).

## Decision

1. **Profile credentials in a plan of a review request are a namespace setting (owner, 2026-12-05).** The namespace setting `reviewRequestPlans.profiles` has two values:
   - `none`, the default. A plan with the source kind `forge` of a branch that is not protected opens no profile. A plan that needs a credential fails with `job.ErrSecretsWithheld`. The error names the setting.
   - `read`. The plan opens each profile with the access `read`, as any plan does.

   A change to `read` needs `namespace:manage` and a fresh authentication (ADR 227), and writes an audit entry. The fact document of `profile.open` holds the source kind and the protection of the branch, so a gate can narrow `read` to some profiles.
2. **Review units in Milestone 5 (owner, 2026-12-05).** Milestone 5 gives a temporary stack or workspace for each open review request. The server makes it for the review request and removes it when the review request closes.

## Benchmarks

Designed against these, as a comparison only, never a compliance claim:

- GitHub Actions gives secrets to a `pull_request` workflow of a branch in the same repository, and none to a fork. HCP Terraform runs no speculative plan for a fork, and plans a branch of the same repository with the variables of the workspace. Decision 1 gives the stricter default and lets a team choose the behavior of these products.
- Pulumi Cloud review stacks make a stack for each pull request and destroy it when the pull request closes. Decision 2 gives the same path to a team.

## Consequences

- RFC 27 records the answers in its Outcome section. Work item PR-11 of RFC 27 builds decision 1.
- Until the setting ships, each plan with the source kind `forge` of a branch that is not protected opens no profile. The OpenSpec change `start-plan-on-push-review` holds this rule. No OpenSpec change builds the setting yet.
- With `read`, the plan opens each profile as any plan does. So the setting `untrustedSourceCredentials` of ADR 353 still applies, for example `proxy-only`. With `none`, no profile opens, whatever that setting holds.
- Decision 1 covers plans only. It does not give the credentials of an apply of a review unit.
- Decision 2 moves part of RFC 43 and RFC 55 into Milestone 5. A new OpenSpec change specifies the review unit. These questions stay open, and the change waits for their answers:
  - Whether a review unit applies with no person. This is owner decision D10 of RFC 55, which amends ADR 267 decision 9.
  - Which profile credentials and secrets an apply of a review unit gets. The code of a branch that is not protected runs in that apply.
  - Whether a review unit comes from a preview rule and a blueprint (RFC 55), or from the code location of the unit.
  - Whether a review unit gets a destroy time as a safety net (RFC 43), and the default of `afterDestroy` (owner decision D8 of RFC 43).
- The end date of Milestone 5 moves by the time of the new change. It also moves by the time of the parts of RFC 43 and RFC 55 that the change needs.

## Changelog

- 2026-12-05, amendment (ADR 409), with the owner's word of 2026-12-05:
  decision 1 says "A plan with the source kind `forge` of a branch
  that is not protected opens no profile." The words stay. Under `none`,
  the ref decides for every source kind, and a start by hash or file set
  opens no profile. Read ADR 409 decision 1.
