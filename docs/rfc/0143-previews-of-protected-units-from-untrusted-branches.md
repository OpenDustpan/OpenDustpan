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
3. **Where the rules live (owner, 2026-12-05).** The rules live in a profile, or in the repository on the protected branch, "just like Pulumi". ADR 411 records this decision. The server never reads a rule from the branch under review. The config of each unit names one source of its rules, a profile or the repository. The server never reads both for one unit, never merges them and never chooses between them. The API shows the effective source of each unit (owner, 2026-12-05; ADR 411 decision 4).

4. **The path allowlist and validation are separate (owner, 2026-12-05).** The path allowlist comes from OpenDustpan, separate from any validation. The server enforces it. A branch that touches a path outside the input paths needs a preview approval. The CI and the validators of the team keep running from the branch of the review request, as today. They do not have to load from the protected branch. The reason is usability. A validator that loads only from the protected branch blocks each legitimate change to that validator.

5. **Every integration mode (owner, 2026-12-05).** The feature works in each review mode of ADR 299 decision 1. This includes mode 4, with no change orders. Previews and preview approvals work through comments on the review request. See "Effect on other features".
6. **OpenDustpan gates the merge (owner, 2026-12-05).**
   - A comment approves the preview. The approval of the review request on the forge approves the merge.
   - The server refuses to merge without a valid preview approval for the current head. This also holds for a unit that applies after the merge.
   - `dustpan apply` and `dustpan up`: the server merges when the rules allow it. The apply timing of the unit (ADR 359 decision 9) then sets the order:
     - apply after the merge: the run after the merge applies;
     - apply before the merge: the server applies, then it merges.
   - Enforcement: the required summary check of ADR 359 decision 3 stays pending until a valid preview approval exists for the head SHA. So the forge blocks a merge by a person.
   - The server reads whether the branch protection requires the summary check. When it does not, the API and the plan comment show `merge gate not enforced: required check missing`.
7. **No fresh sign-in for a comment approval (owner, 2026-12-05).** A preview approval through a comment needs no fresh authentication (ADR 227). This is a documented property of the forge-only use of OpenDustpan. A team that drives its IaC only through the forge relies on the security of its forge accounts. The user documentation states this.
8. **What a person approves (owner, 2026-12-05).**
   - For each head, the server posts a comment. The comment names the short SHA and links to the exact head commit.
   - A person approves with the comment command `dustpan approve preview`.
   - On GitHub, the command carries the short SHA from the comment of the server: `dustpan approve preview <sha>`. An issue comment on GitHub has no reply thread (see "Forge facts").
   - On GitLab, the command is a reply in the discussion that the server started for that head.
   - The server refuses a stale approval. A SHA that is not the current head is stale. A reply in the discussion of an earlier head is stale.
   - On each new push, the server posts a new comment. It edits the earlier comment to mark it stale.
   - After an approval, the server posts its own comment. That comment names the user and the time.
   - The server stores the approval. A later edit or deletion of the comment of the user has no effect.
9. **Who approves (owner, 2026-12-05).** This extends direction 2.
   - The default approvers are the unit administrators and the unit owners. A team can configure them.
   - The author never approves. "Author" includes each account that pushed a commit to the review request or authored a commit in it. GitLab has a similar setting (see "Forge facts"). Item 30 gives how the server maps these accounts.
   - The server replies to a refused command. The reply names the rule that refused it.

ADR 411 records direction 3. It changes ADR 230 decision 1 and ADR 222 decision 6. Directions 5 to 9 change other ADRs. See "ADR check".

## Effect on other features

The owner expects direction 5 to steer other features toward work in each integration mode.

- **Change approvals in mode 4.** ADR 299 decision 1 gives mode 4 "no approval". Preview approvals in mode 4 change that for previews. Change approvals in mode 4 could use the same comment path. A later RFC decides that.
- **Review units.** A review unit (ADR 405 decision 2) plans an untrusted ref too. Its plan uses the same gate and the same comment approvals, in each mode. A review unit is an ephemeral unit that a review request starts and ends (owner, 2026-12-05). One ephemeral-unit model has two origins: a blueprint and a review request.
  - Owner decision (2026-12-05, ADR 413): a review unit runs with the preview entries of its source unit: the read entries with the flag "allowed for untrusted previews". Its plans and applies use the preview approvals and the input-path rules of this RFC.
  - Call of the lead: the token claim `unit_origin` is not added. The preview credential limits what branch code can reach.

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
15. The allowlist and the approval rules live in a profile, or in the repository, read only from the protected branch (owner direction 3, ADR 411).
16. Follow-up: a schema on the server for each input file. The server then validates the values itself. The same schema can give an edit-inputs form in the console.

### Approvals

17. An approval of a preview uses an approval rule (ADR 225). The default approvers are the unit administrators and `unitOwners` (owner directions 2 and 9).
18. An approval binds to the source head SHA (item 23). A new push resets it (owner direction 8). ADR 299 decision 21 binds a trusted comment on a fork in the same way.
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
    On GitHub, branch protection does not apply to repository administrators by default. A person with that right can merge while the summary check is pending (see "Forge facts"). Item 29 shows this state. The user documentation keeps it as a residual risk.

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

### Merge gate state and author accounts

These two items are calls of the lead and the PM (2026-12-05). They are not owner decisions.

29. The server reads whether administrators can bypass the branch protection. When they can, the API and the plan comment show a separate state, `merge gate enforced except for admins`. The state `merge gate not enforced: required check missing` of direction 6 stays for a missing required check.
30. "Never the author" (direction 9) excludes these accounts:
    - the account that opened the review request;
    - the account of the Git author and of the Git committer of each commit in the review request, mapped to forge accounts through the forge;
    - the account that pushed a commit, only where the push event of the forge names that account.

    The rule fails closed. The server refuses a comment approval while the forge cannot map the Git author or the Git committer of any commit in the review request to an account. The reply names that commit and the field.

## Open questions

None. The owner answered the last question on 2026-12-05. ADR 413 records the answer. The question stays below as a record.

1. **An untrusted ref with a static-key profile.** (a) Refuse to open such a profile for an untrusted ref, whatever the gate says. (b) Allow it with an opt-in that a person records, with a fresh authentication and an audit entry. A static key has no short lifetime, so a leak lasts until a person rotates it.
   - Owner input (2026-12-05): the server cannot detect an unsafe static key. A read-only kubeconfig and a root token look the same. Some teams use static keys for good reasons, and a move to OIDC and the proxy takes time.
   - Proposal of the lead (the owner has not answered), which replaces the earlier proposal:
     - A unit can name a preview credential that is separate from its apply credential. The preview credential is a profile, or a credential in a profile. Example: a read-only kubeconfig for previews and a read-write kubeconfig for applies.
     - The profile owner can set an explicit flag "allowed for untrusted previews" on a credential. The server stores and audits the flag. The server makes no judgement about the key itself.
     - A flagged credential opens for a preview under the input-path rules. An unflagged credential opens only after a preview approval.
     - The docs and the console recommend the job proxy. The proxy is never required.
   - Owner decision (2026-12-05), recorded in ADR 413:
     - A static secret in a profile can carry `access: read` or `access: write`. The server exports it only to an open with that access. The plan phase opens with read, and the apply phase opens with write.
     - So one profile for each unit can hold the shared config, a read credential and a write credential. A plan never receives a write-only secret.
     - The flag "allowed for untrusted previews" sits on read entries: a static entry or a login block. The profile owner sets it. Setting the flag writes an audit entry. The server judges nothing about the key.
     - A flagged entry previews under the input-path rules. An unflagged entry previews an untrusted ref only after a preview approval. A write entry never reaches a plan.
     - The docs and the console recommend the proxy. The proxy is never required.
     - A team can still split its credentials into several profiles through imports. It does not have to.
     - QRU-2 is closed: a review unit runs with the read entries of its source unit that have the flag.

## ADR check

Read: `docs/adr/INDEX.md`, ADR 353, ADR 405, ADR 409, ADR 411, ADR 205 decision 3, ADR 213 decision 2 and ADR 222 decisions 5 and 6. Read also ADR 224 decision 5, ADR 225, ADR 226 decision 13, ADR 227 and ADR 230 decision 1. Read also ADR 271 decision 7, ADR 299 decisions 1, 2, 20, 21 and 23, and ADR 359.

- ADR 353 decision 1: the gate is an opt-in setting. The proposal keeps that.
- ADR 405 decision 1 and ADR 409 decision 1: `none` stays the default. Proposal item 4 adds a third value. That needs a new ADR that extends ADR 409 decision 1.
- ADR 224 decision 5: "a profile can also hold gates". Owner direction 3 (a rule in a profile) fits this.
- ADR 230 decision 1 and ADR 222 decision 6 (both owner): ADR 411 (owner, 2026-12-05) changes both. Direction 3 fits ADR 411, decision 4 included (one source for each unit).
- ADR 359, Consequences: "A comment never passes a gate." Direction 6 changes this: the summary check waits for a preview approval from a comment.
- ADR 271 decision 7. Direction 8 changes this text for preview approvals:

  > A comment never approves, never makes an approval intent or an approve link, and never passes a gate.
- ADR 299 decision 1 gives mode 4 "no approval". ADR 299 decision 2 refuses mode 4 while a requirement source holds. Direction 5 changes both for preview approvals.
- ADR 227: a fresh authentication window. ADR 359 "Not decided here" asks how a review on the forge meets it. Direction 7 answers this for preview approvals: no fresh sign-in.
- ADR 222 Contradictions item 7. Direction 9 keeps this rule and widens "author" for preview approvals:

  > The author never approves a change order (ADR 192 decision 5).
- ADR 359 decision 9: apply timing at each level. Direction 6 uses it and does not change it.
- The ADR that records directions 5 to 9 must name each change above in its "Changes:" list.
- ADR 299 decision 23 ("Plan with credentials as me") is a separate path. This RFC does not change it.
- Review requests from a fork keep ADR 299 decisions 20 and 21. This RFC covers branches that are not protected, not forks.

## Forge facts

Each fact comes from the public docs of the forge, read on 2026-12-05.

GitHub:

- The conversation of a pull request uses the issue comments API. (<https://docs.github.com/en/rest/issues/comments>)

  > Every pull request is an issue, but not every issue is a pull request.

  - "Create an issue comment": `POST /repos/{owner}/{repo}/issues/{issue_number}/comments`.
  - "Update an issue comment": `PATCH /repos/{owner}/{repo}/issues/comments/{comment_id}`. The server marks its stale comment with this call.
  - The comment object has `user`, `created_at` and `updated_at`. It has no field for a parent comment, so issue comments have no replies.
- A pull request review comment needs a `commit_id` and a place in the diff. (<https://docs.github.com/en/rest/pulls/comments>)
  - "Create a reply for a review comment" is `POST /repos/{owner}/{repo}/pulls/{pull_number}/comments/{comment_id}/replies`.
  - Its docs say: "Replies to replies are not supported."
  - So the server uses issue comments, and the command carries the SHA.
- The `issue_comment` webhook event is "activity relating to a comment on an issue or pull request". Its actions include `created`, `edited` and `deleted`. (<https://docs.github.com/en/webhooks/webhook-events-and-payloads#issue_comment>)
- The server reads the required checks of the protected branch through two calls:
  - "Get status checks protection": `GET /repos/{owner}/{repo}/branches/{branch}/protection/required_status_checks`. (<https://docs.github.com/en/rest/branches/branch-protection>)
  - "Get rules for a branch": `GET /repos/{owner}/{repo}/rules/branches/{branch}`. It "Returns all active rules that apply to the specified branch." (<https://docs.github.com/en/rest/repos/rules>)
- "all required status checks must pass before collaborators can merge changes into the protected branch". By default, "the restrictions of a branch protection rule don't apply to people with admin permissions to the repository". The option "Do not allow bypassing the above settings" applies them to administrators too. (<https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-protected-branches/about-protected-branches>)

GitLab:

- Merge request threads (<https://docs.gitlab.com/api/discussions/>):
  - "Create new merge request thread": `POST /projects/:id/merge_requests/:merge_request_iid/discussions`.
  - "Add note to existing merge request thread": `POST /projects/:id/merge_requests/:merge_request_iid/discussions/:discussion_id/notes`.
  - "Modify an existing merge request thread note": `PUT /projects/:id/merge_requests/:merge_request_iid/discussions/:discussion_id/notes/:note_id`.
  - "Retrieve a merge request discussion item": `GET /projects/:id/merge_requests/:merge_request_iid/discussions/:discussion_id`.
  - A note has `author`, `created_at`, `updated_at` and `system`.
- Comment events "are triggered when a new comment is made or edited". `object_attributes.action` is `create` or `update`. (<https://docs.gitlab.com/user/project/integrations/webhook_events/>)
- The setting "Prevent approvals by users who add commits" excludes the Git author and the Git committer of each commit. (<https://docs.gitlab.com/user/project/merge_requests/approvals/settings/>)

  > By default, the Git author and Git committer of each commit can approve a merge request.

  > A rebase changes the Git committer but preserves the Git author.

- External status checks: "Set status of an external status check" is `POST /projects/:id/merge_requests/:merge_request_iid/status_check_responses`, with `sha`. The page says "Tier: Ultimate". (<https://docs.gitlab.com/api/status_checks/>)

Not confirmed by these docs:

- The example payload of a GitLab comment event has no `discussion_id`. The server can read its own discussion through the API to find the reply.
- The GitHub webhook page does not list the fields `comment.user` and `issue.pull_request` for `issue_comment`.
- The GitHub rules page does not list the rule types that "Get rules for a branch" returns. The ruleset list on the same page includes `required_status_checks`.
- The permission that the two GitHub read calls need. The pages state permissions for writes only.
- How GitLab blocks a merge on the summary check, and how the server reads that the check is required. The status check API does not say how `pending` affects a merge.
- How the server maps the account that pushed a commit to a forge account. The GitLab setting covers the Git author and the Git committer, not the account that pushed. Item 30 relies only on a push event that names the account.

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
