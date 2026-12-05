---
rfc: 143
title: Previews of protected units from untrusted branches
status: discussing
created: 2026-12-05
---

# RFC 143. Previews of protected units from untrusted branches

Status: discussing. This RFC edits no ADR. It is security text: it decides when a plan of code from a branch that is not protected gets the credentials of a profile.

In this RFC, "preview" means the preview of the Pulumi CLI or the plan of OpenTofu. Both run as a plan phase of a job. The API and the code say `plan` (ADR 195 decision 1). The "preview rule" of RFC 55 and ADR 407 is a different object. This RFC does not use that term. A "protected unit" is a production stack or workspace whose profiles hold real credentials. An "untrusted branch" is a ref that is not protected (ADR 409 decision 1).

## Problem

Teams want to see a preview of a change to a production stack or workspace before the merge. The change is on a branch that is not protected. Today such a plan opens no profile by default (ADR 405 decision 1, as ADR 409 decision 1 changes it):

> With `reviewRequestPlans.profiles` set to `none`, a plan of a ref that is not protected opens no profile. This holds for each source kind, not only `forge`.

The other value, `read`, opens each profile with the access `read`. That is all or nothing. A team must choose between no preview and production credentials for each branch.

Facts that make the choice hard:

- Some profile providers support only a static key or a root token. The profile stores it. A plan that opens the profile can read it. No OIDC exchange or short lifetime limits the damage.
- Most changes are benign. A typical self-service change edits config or inputs: a `.tfvars` file, a JSON file or a YAML file.
- The risk is code that the plan runs. Examples: a new or custom provider, a module from a new source, an `external` data source, or config that sends the key to another host.

The owner raised this problem on 2026-12-05.

## Owner direction

These are decisions of the project owner. An ADR records them when this RFC is accepted.

1. **Input paths (owner, 2026-12-05).** A team may permit changes to specific files only. These are the "input paths", for example `.tfvars`, JSON or YAML files. A change that touches only input paths previews safely, also for a production unit. The unit owners own the validation of those files.
2. **Approvals of previews (owner, 2026-12-05).** Approval rules for previews work like the approvals of a change. The default approvers are the unit administrators and the unit owners. A team can configure them.
3. **Where the rules live (owner, 2026-12-05).** The rules live as in Pulumi ESC: in a profile, or in the repository. A rule from the repository is read only from the protected branch. The server never reads it from the branch under review.

4. **The path allowlist and validation are separate (owner, 2026-12-05).** The path allowlist comes from OpenDustpan, separate from any validation. The server enforces it. A branch that touches a path outside the input paths needs a preview approval. The CI and the validators of the team keep running from the branch of the review request, as today. They do not have to load from the protected branch. The reason is usability. A validator that loads only from the protected branch blocks each legitimate change to that validator.

Direction 3 conflicts with ADR 230 decision 1 and ADR 222 decision 6 (both owner). See "ADR check".

## Options

1. **Do nothing.** Keep `none` and `read` (ADR 405, ADR 409). Cost: no preview of a production unit from a branch, or every branch gets the credentials. Gives: no new code.
2. **Approval only.** Each preview of an untrusted branch waits for an approval, then opens the profiles. Cost: an approval for each config edit, so people approve without reading. Gives: one simple rule.
3. **Input paths only.** A diff that touches only input paths opens the profiles. Any other diff opens none. Cost: no preview for a code change, also after a review. Gives: safe self-service config edits.
4. **A gate from the diff: input paths, a built-in classifier and approvals.** The server decides from the diff, before any credential opens. Cost: a classifier to keep current with each tool. Gives: a preview for most changes with no approval, and a clear path for the rest.

## Proposal

Option 4. The items below are a proposal, not decisions.

### The decision comes from the diff, before any credential opens

1. The server decides before the plan phase opens a profile. The input is the diff only. No code of the branch runs before the decision.
2. The server computes the diff against the merge base of the branch and the protected branch. It reads both trees from forge-verified commits through the forge connection (ADR 226 decision 13, ADR 353 decision 4 item 1). A commit that the start request names by hash never counts.
3. The decision is a gate at the decision point `change.plan` (ADR 353 decision 4 item 5). ADR 353 decision 1 makes it an opt-in setting. Until a team turns it on, ADR 405 and ADR 409 apply unchanged.
4. To open profiles for an untrusted ref, the gate needs a third value of `reviewRequestPlans.profiles`, for example `by-rule`. Under `by-rule`, a plan of an untrusted ref opens its profiles only when the gate allows the preview. `none` stays the default.

### The built-in classifier

5. The built-in classifier is the default when a team sets no rule. It reads the diff and gives a list of reasons. Each reason needs an approval.
6. These changes need approval:
   - a new or changed provider, plugin, or hash in a lock file;
   - a changed module source;
   - an `external` data source, an `http` data source and similar data sources;
   - a provisioner, including `local-exec`;
   - a new reference to a credential-carrying input outside its provider block;
   - for the Pulumi CLI: any change to program code, and any change to a dependency.
7. A change to config only, or to resource attributes only, runs with no approval.

### Input-path rules

8. An input-path rule names a set of paths. A diff that touches only matching paths runs with no approval. The rule can use a path set and the fact `paths.only["<set>"]` (ADR 226 decision 13).
9. The server always adds its own path checks. A rule cannot turn them off:
   - The server refuses a symlink and a submodule in the diff.
   - A rename matches only when both the old path and the new path match.
   - A glob matches the full path name, never a part of it.
   - Some known risky files always need approval. Examples: `environment:` imports and secure values in `Pulumi.<stack>.yaml`, and each `*.auto.tfvars` file.

### Validation of input values

10. Validation of the input values must finish before the profiles open. A value can redirect a provider endpoint or a URL, and so send the key out.
11. The base is owner direction 4. The server enforces the path allowlist. The validators and the CI of the team run from the branch of the review request.
12. Design: the validator files, the CI workflow files and the rule files are never input paths. The server refuses an input-path rule that matches one of them. So a branch that changes any of them needs a preview approval.
13. A passing check from an unchanged validator thus has a meaning. A maintainer sees each change to the validation itself, because that change needs an approval.
14. Optional: the rule can name a required check. When the rule names one, these conditions apply:
    - The check must pass on the exact commit SHA of the preview.
    - The server accepts only a check run from a named app ID. The rule stores the app by its stable ID (ADR 362), never by a name.
    - The server never accepts a commit status. Any principal with write access can post a commit status through the API of the Git host.
15. The allowlist and the approval rules live in a profile, or in the repository, read only from the protected branch (owner direction 3).
16. Follow-up: a schema on the server for each input file. The server then validates the values itself. The same schema can give an edit-inputs form in the console.

### Approvals

17. An approval of a preview uses an approval rule (ADR 225). The default approvers are the unit administrators and `unitOwners` (owner direction 2).
18. An approval binds to the source head SHA (item 23). A new push resets it. ADR 299 decision 21 binds a trusted comment on a fork in the same way.
19. The preview record names the reason that the preview ran:
    - the rule and the matched paths; or
    - the approver and the reasons of the classifier.

### Layers

20. This gate is one layer. It stacks with these layers, and each one stays:
    - the credential rule for each start of a plan (ADR 299 decision 20);
    - the OIDC claims of an issued token, where `ref_protected` already exists (ADR 205 decision 3). A cloud trust policy can refuse an unprotected ref;
    - `proxy-only` credentials for an untrusted source (ADR 353 decision 4 item 2);
    - an optional allowlist of providers, each pinned by its hash.

### Residual risk

21. A compromised version of a provider that is already in use passes the classifier. Its hash does not change in the diff.
22. An approver role that is too narrow, or too wide, weakens the approval. The default (unit administrators and unit owners) can be wrong for a team.

### Merge-result commits

A forge can test a merge commit in place of the source head. GitLab merged results pipelines and the GitHub merge queue do this. A GitLab merged results pipeline tests "a temporary merged commit" that is in neither branch. (<https://docs.gitlab.com/ci/pipelines/merged_results_pipelines/>)

23. An approval binds to the source head SHA, never to a merge commit. A move of the target branch does not reset the approval. A new push to the source branch resets it.
24. The path rule runs on the diff of the author: from merge-base(target, source head) to the source head. The server also checks the content that it will plan (item 25).
25. The server plans the merge result. Before any credential opens, the server builds or reads the merge commit itself. Then it verifies two facts:
    - The parents of the merge commit are the current head of the protected target branch and the approved source head.
    - The diff from the target head to the merge result touches no path outside the diff of the author.

    An extra path fails closed and needs an approval. A conflict resolution or an earlier entry of a merge train can add such a path.
26. A CI check result counts for a merge commit only when the forge reports its source SHA and its target SHA. The source SHA must equal the approved head. The target SHA must be a commit of the protected branch.
    - GitLab gives `CI_MERGE_REQUEST_SOURCE_BRANCH_SHA` and `CI_MERGE_REQUEST_TARGET_BRANCH_SHA`. The target SHA is present only in merged results pipelines. The source SHA is empty in a merge request pipeline. (<https://docs.gitlab.com/ci/variables/predefined_variables/>)
    - GitHub gives `head_sha` and `base_sha` in the `merge_group` event. `head_sha` is the SHA of the merge group. `base_sha` is the SHA of the parent commit of the merge group. (<https://docs.github.com/en/webhooks/webhook-events-and-payloads#merge_group>)
    - The `merge_group` payload has no field for the head SHA of each pull request in the group. The server gets the source SHA from the parents of the merge commit (item 25).
    - In a `pull_request` run, `GITHUB_SHA` is the last merge commit on `refs/pull/<number>/merge`. The server reads the two parents from that commit. (<https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows>)
27. Merge trains and merge queues: a check result from a train pipeline counts only for its position in the train. The plan of a position includes the changes of the earlier entries. Before any credential opens, the server verifies the approval of each earlier entry, or it fails closed.
    - GitLab: each merge train pipeline includes the changes of the merge requests ahead of it. When a pipeline fails, GitLab removes that merge request and restarts the later pipelines. (<https://docs.gitlab.com/ci/pipelines/merge_trains/>)
    - GitHub: a merge group includes the latest base branch and the pull requests ahead of it in the queue. When a check fails, GitHub removes that pull request and makes the later groups again. (<https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/configuring-pull-request-merges/managing-a-merge-queue>)
28. Two facts are not confirmed by these docs, so the proposal does not rely on them:
    - that a move of the target branch always gives a new merge commit SHA;
    - that `base_sha` of a later merge group is the head of the protected branch. It might be an earlier merge group, so item 26 accepts it only when it is a commit of the protected branch.

## Open questions

These need the owner.

1. **An untrusted ref with a static-key profile.** (a) Refuse to open such a profile for an untrusted ref, whatever the gate says. (b) Allow it with an opt-in that a person records, with a fresh authentication and an audit entry. A static key has no short lifetime, so a leak lasts until a person rotates it.
2. **A new token claim `unit_origin`.** A review unit (ADR 405 decision 2) could get the claim `unit_origin` and the stable ID of its source unit. A cloud trust policy can then tell a review unit from the production unit. The claim also feeds the open questions QRU-2 and QRU-3 of the review units. ADR 205 decision 1 calls the claim set a one-way door, so a new claim needs care.
3. **A rule in both a profile and the repository.** Which one wins? (a) The profile. (b) The repository file of the protected branch. (c) Both apply, and each can only add a requirement, as ADR 222 decision 5 says for gates.

## ADR check

Read: `docs/adr/INDEX.md`, ADR 353, ADR 405, ADR 409, ADR 205 decision 3, ADR 213 decision 2, ADR 222 decisions 5 and 6, ADR 224 decision 5, ADR 225, ADR 226 decision 13, ADR 230 decision 1, and ADR 299 decisions 20, 21 and 23.

- ADR 353 decision 1: the gate is an opt-in setting. The proposal keeps that.
- ADR 405 decision 1 and ADR 409 decision 1: `none` stays the default. Proposal item 4 adds a third value. That needs a new ADR that extends ADR 409 decision 1.
- ADR 224 decision 5: "a profile can also hold gates". Owner direction 3 (a rule in a profile) fits this.
- ADR 230 decision 1 (owner): "No repository file holds them, and the server reads none." ADR 222 decision 6 (owner) says the same. Owner direction 3 (a rule in the repository) conflicts with both. The ADR that records direction 3 must amend them for rules of previews.
- ADR 299 decision 23 ("Plan with credentials as me") is a separate path. This RFC does not change it.
- Review requests from a fork keep ADR 299 decisions 20 and 21. This RFC covers branches that are not protected, not forks.

## Prior art

Each fact comes from the public docs of the product, read on 2026-12-05.

- **GitHub Actions.** "With the exception of `GITHUB_TOKEN`, secrets are not passed to the runner when a workflow is triggered from a forked repository." (<https://docs.github.com/en/actions/security-for-github-actions/security-guides/using-secrets-in-github-actions>)
- **GitHub Actions environments.** An environment can have required reviewers and a rule for the branches and tags that can deploy. A job can access the secrets of an environment only after its protection rules pass. (<https://docs.github.com/en/actions/managing-workflow-runs-and-deployments/managing-deployments/managing-environments-for-deployment>)
- **HCP Terraform.** It can run speculative plans for pull requests. "HCP Terraform doesn't run speculative plans for pull requests that originate from forks of a repository." (<https://developer.hashicorp.com/terraform/cloud-docs/run/ui>)
- **GitLab.** A protected variable is "available only to pipelines that run on protected branches or protected tags." By default, pipelines from forked projects cannot access the variables of the parent project. (<https://docs.gitlab.com/ci/variables/>)
- **Pulumi Cloud.** Review stacks are created when a pull request opens and destroyed when it is merged or closed. They are configured at the branch level. (<https://www.pulumi.com/docs/deployments/deployments/review-stacks/>)
- **Pulumi ESC.** Pulumi ESC can act as an OIDC provider. It issues signed, short-lived tokens that a cloud exchanges for temporary credentials, in place of hard-coded credentials. (<https://www.pulumi.com/docs/esc/environments/configuring-oidc/>)

## Checklist

- [x] Tolerates asynchronous replication between installations: each namespace writes only its own half, under its own fence, and no write waits for another installation (ADR 248 decisions 3, 6 and 9). The gate, the rule and the approval belong to the namespace of the unit. No check waits for another installation.

## Outcome

Empty until the RFC is accepted or dropped.
